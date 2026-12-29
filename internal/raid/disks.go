package raid

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Disk is a disk or partition of the host and what it is used for.
type Disk struct {
	// ID changes when the letter now belongs to another disk or the content
	// changed. Requests name disks by ID, so a stale page cannot hit the
	// wrong disk.
	ID        string `json:"id"`
	Name      string `json:"name"` // kernel name, e.g. sdb1
	Partition bool   `json:"partition"`
	SizeBytes int64  `json:"size_bytes"`
	Model     string `json:"model"`
	Serial    string `json:"serial"`
	Transport string `json:"transport"`
	SSD       bool   `json:"ssd"`
	// Free disks can be used for an array. Reason says why not.
	Free   bool   `json:"free"`
	Reason string `json:"reason,omitempty"`
	// Content describes old data that must be erased first ("" = blank).
	Content string `json:"content,omitempty"`
	// Array is set when the disk is a former member of this running array.
	Array string `json:"array,omitempty"`

	parts []string // partitions, erased together with the disk
}

// flag accepts the booleans of all lsblk versions (true, "1", 1).
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = s == "1" || s == "true"
	return nil
}

type node struct {
	Name       string      `json:"kname"`
	Type       string      `json:"type"`
	Size       json.Number `json:"size"`
	Model      string      `json:"model"`
	Serial     string      `json:"serial"`
	Transport  string      `json:"tran"`
	Rotational flag        `json:"rota"`
	ReadOnly   flag        `json:"ro"`
	FSType     string      `json:"fstype"`
	Label      string      `json:"label"`
	UUID       string      `json:"uuid"`
	Mount      string      `json:"mountpoint"`
	Children   []node      `json:"children"`
}

func (n *node) size() int64 { v, _ := n.Size.Int64(); return v }

// Virtual devices that show up with type "disk" but are none.
var virtualRe = regexp.MustCompile(`^(zd|zram|ram|loop|nbd|rbd|drbd|fd|sr)\d|^mmcblk\d+(boot|rpmb)`)

func (m *Manager) lsblk(ctx context.Context) ([]node, error) {
	out, err := m.run.Run(ctx, "", "lsblk", "-J", "-b", "-o",
		"KNAME,TYPE,SIZE,MODEL,SERIAL,TRAN,ROTA,RO,FSTYPE,LABEL,UUID,MOUNTPOINT")
	if err != nil {
		return nil, fmt.Errorf("list disks: %w", err)
	}
	var r struct {
		Devices []node `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("parse lsblk: %w", err)
	}
	return r.Devices, nil
}

func find(nodes []node, name string) *node {
	for i := range nodes {
		if nodes[i].Name == name {
			return &nodes[i]
		}
		if n := find(nodes[i].Children, name); n != nil {
			return n
		}
	}
	return nil
}

// busy says why n itself or anything on it must not be touched.
func busy(n *node, vm map[string]string) string {
	if n.Mount != "" {
		if n.Mount == "[SWAP]" {
			return "used as swap"
		}
		return "mounted at " + n.Mount
	}
	if v := vm[n.Name]; v != "" {
		return "passed through to VM " + v
	}
	switch n.FSType {
	// Active pools hold no children in lsblk, so never offer them.
	case "zfs_member":
		return "belongs to a ZFS pool"
	case "LVM2_member":
		return "belongs to LVM"
	case "ceph_bluestore":
		return "belongs to Ceph"
	}
	for i := range n.Children {
		c := &n.Children[i]
		if c.Type != "part" {
			if strings.HasPrefix(c.Name, "md") {
				return "member of /dev/" + c.Name
			}
			return "in use by " + c.Name + " (" + c.Type + ")"
		}
		if r := busy(c, vm); r != "" {
			return c.Name + " is " + r
		}
	}
	return ""
}

func content(n *node) string {
	var parts []string
	switch {
	case n.FSType == "linux_raid_member":
		parts = append(parts, "old RAID member")
	case n.FSType != "":
		parts = append(parts, n.FSType)
	}
	if n.Label != "" {
		parts = append(parts, `"`+n.Label+`"`)
	}
	s := strings.Join(parts, " ")
	for i := range n.Children {
		c := content(&n.Children[i])
		if c == "" {
			c = "unformatted"
		}
		if s != "" {
			s += ", "
		}
		s += "partition " + n.Children[i].Name + ": " + c
	}
	return s
}

func hexOnly(s string) string {
	return strings.NewReplacer("-", "", ":", "").Replace(strings.ToLower(s))
}

// uuids maps the UUID of each array to its name, taken from its members.
func uuids(nodes []node, arrays []Array) map[string]string {
	out := map[string]string{}
	for _, a := range arrays {
		for _, mem := range a.Members {
			if n := find(nodes, mem.Name); n != nil && n.FSType == "linux_raid_member" && n.UUID != "" && mem.State != "faulty" {
				out[hexOnly(n.UUID)] = a.Name
				break
			}
		}
	}
	return out
}

func (m *Manager) disks(nodes []node, arrays []Array) []Disk {
	member := map[string]string{}
	for _, a := range arrays {
		for _, mem := range a.Members {
			member[mem.Name] = a.Name
		}
	}
	ids := uuids(nodes, arrays)
	vm := m.vmDisks()
	out := []Disk{}
	add := func(n, parent *node, blocked string) {
		d := Disk{Name: n.Name, Partition: parent != nil, SizeBytes: n.size(), Model: strings.TrimSpace(n.Model),
			Serial: strings.TrimSpace(n.Serial), Transport: n.Transport, SSD: !bool(n.Rotational), Content: content(n)}
		if parent != nil {
			d.Model, d.Serial, d.Transport = strings.TrimSpace(parent.Model), strings.TrimSpace(parent.Serial), parent.Transport
		}
		for i := range n.Children {
			d.parts = append(d.parts, n.Children[i].Name)
		}
		d.Reason = blocked
		if a := member[n.Name]; a != "" {
			d.Reason = "member of /dev/" + a
		} else if d.Reason == "" {
			d.Reason = busy(n, vm)
		}
		if d.Reason == "" && bool(n.ReadOnly) {
			d.Reason = "read-only"
		}
		if n.FSType == "linux_raid_member" && len(n.Children) == 0 {
			d.Array = ids[hexOnly(n.UUID)]
		}
		d.Free = d.Reason == ""
		d.ID = strings.Join([]string{d.Name, d.Serial, fmt.Sprint(d.SizeBytes), n.UUID, d.Content}, "|")
		out = append(out, d)
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Type != "disk" || virtualRe.MatchString(n.Name) || strings.HasPrefix(n.Name, "md") || n.size() == 0 {
			continue
		}
		add(n, nil, "")
		// A whole disk given to a VM or array includes its partitions.
		blocked := ""
		if v := vm[n.Name]; v != "" {
			blocked = "passed through to VM " + v
		} else if a := member[n.Name]; a != "" {
			blocked = "on a member of /dev/" + a
		}
		for j := range n.Children {
			if c := &n.Children[j]; c.Type == "part" && c.size() > 10<<20 {
				add(c, n, blocked)
			}
		}
	}
	return out
}

var vmDiskRe = regexp.MustCompile(`^(?:ide|sata|scsi|virtio)\d+:\s*(?:file=)?(/dev/[^,\s]+)`)

// vmDisks finds physical disks passed through to VMs of this Proxmox host.
// Nothing in the kernel marks them as used while the VM is off.
func (m *Manager) vmDisks() map[string]string {
	out := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(m.QemuDir, "*.conf"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if g := vmDiskRe.FindStringSubmatch(line); g != nil {
				dev := g[1]
				if real, err := filepath.EvalSymlinks(dev); err == nil {
					dev = real
				}
				out[filepath.Base(dev)] = strings.TrimSuffix(filepath.Base(f), ".conf")
			}
		}
	}
	return out
}

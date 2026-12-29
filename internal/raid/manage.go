package raid

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/sysexec"
	"github.com/Phydran6/LocoStor/internal/tasks"
	"github.com/Phydran6/LocoStor/internal/valid"
)

// Manager changes md arrays with mdadm. It runs in the host agent, because
// a container can see the host's arrays but not reliably manage them.
type Manager struct {
	run   sysexec.Runner
	tasks *tasks.Manager

	ProcRoot string
	SysRoot  string
	DevRoot  string
	Conf     string // mdadm.conf
	Fstab    string
	QemuDir  string // VM configs of this Proxmox node
	// HasTool reports whether a program is installed.
	HasTool func(name string) bool
	// Demo never writes outside the task log.
	Demo bool
	// retry is the pause before trying to remove a busy member again.
	retry time.Duration
}

// NewManager creates a manager for the real system.
func NewManager(run sysexec.Runner, t *tasks.Manager) *Manager {
	return &Manager{
		run: run, tasks: t,
		ProcRoot: "/proc", SysRoot: "/sys", DevRoot: "/dev",
		Conf: "/etc/mdadm/mdadm.conf", Fstab: "/etc/fstab", QemuDir: "/etc/pve/qemu-server",
		HasTool: func(name string) bool { _, err := exec.LookPath(name); return err == nil },
		retry:   time.Second,
	}
}

// ManagedArray is an array plus what can be done with it.
type ManagedArray struct {
	Array
	// Redundancy is how many more disks may fail.
	Redundancy int `json:"redundancy"`
	// MinDiskBytes is the size a new disk needs at least.
	MinDiskBytes int64 `json:"min_disk_bytes"`
	// InUse says what uses the array ("" = can be deleted).
	InUse string `json:"in_use"`
	// FSType is the file system or volume that can be extended.
	FSType   string `json:"fs_type"`
	SpeedMin int64  `json:"speed_min"` // KiB/s
	SpeedMax int64  `json:"speed_max"`
}

// Overview is everything the RAID page needs.
type Overview struct {
	Installed bool           `json:"installed"` // mdadm
	Arrays    []ManagedArray `json:"arrays"`
	Disks     []Disk         `json:"disks"`
	// Task is the id of the running RAID task, if any.
	Task string `json:"task,omitempty"`
}

// Overview reads the current state.
func (m *Manager) Overview(ctx context.Context) (Overview, error) {
	o := Overview{Installed: m.HasTool("mdadm"), Arrays: []ManagedArray{}, Disks: []Disk{}}
	if t := m.tasks.Running(taskKind); t != nil {
		o.Task = t.Info().ID
	}
	st, err := m.state(ctx)
	if err != nil {
		return o, err
	}
	for i := range st.arrays {
		a := st.arrays[i]
		ma := ManagedArray{Array: a, Redundancy: redundancy(&a), MinDiskBytes: m.sysInt(a.Name, "component_size") * 1024,
			SpeedMin: m.sysInt(a.Name, "sync_speed_min"), SpeedMax: m.sysInt(a.Name, "sync_speed_max")}
		if n := find(st.nodes, a.Name); n != nil {
			ma.InUse = arrayUse(n)
			if resizable(n) {
				ma.FSType = n.FSType
			}
		}
		o.Arrays = append(o.Arrays, ma)
	}
	o.Disks = st.disks
	return o, nil
}

type state struct {
	arrays []Array
	nodes  []node
	disks  []Disk
}

func (m *Manager) state(ctx context.Context) (*state, error) {
	arrays, err := Read(m.ProcRoot, m.SysRoot)
	if err != nil {
		return nil, err
	}
	nodes, err := m.lsblk(ctx)
	if err != nil {
		return nil, err
	}
	return &state{arrays: arrays, nodes: nodes, disks: m.disks(nodes, arrays)}, nil
}

func (m *Manager) md(array, file string) string {
	return filepath.Join(m.SysRoot, "block", array, "md", file)
}

// sysInt reads the first number of an md attribute ("200000 (system)").
func (m *Manager) sysInt(array, file string) int64 {
	f := strings.Fields(readSys(m.md(array, file)))
	if len(f) == 0 {
		return 0
	}
	n, _ := strconv.ParseInt(f[0], 10, 64)
	return n
}

func arrayUse(n *node) string {
	if n.Mount != "" {
		return "mounted at " + n.Mount
	}
	if n.FSType == "zfs_member" {
		return "belongs to a ZFS pool"
	}
	for i := range n.Children {
		c := &n.Children[i]
		if c.Type != "part" {
			return "in use by " + c.Name
		}
		if u := arrayUse(c); u != "" {
			return c.Name + " is " + u
		}
	}
	return ""
}

func resizable(n *node) bool {
	switch n.FSType {
	case "ext4", "xfs", "btrfs":
		return strings.HasPrefix(n.Mount, "/")
	case "LVM2_member":
		return true
	}
	return false
}

// redundancy is the number of further disks that may fail in any case. For
// raid10 more can survive with luck; that is not counted.
func redundancy(a *Array) int {
	missing := a.RaidDisks - a.ActiveDisks
	n := 0
	switch a.Level {
	case "raid1":
		n = a.ActiveDisks - 1
	case "raid4", "raid5", "raid10":
		n = 1 - missing
	case "raid6":
		n = 2 - missing
	}
	return max(n, 0)
}

func redundant(level string) bool {
	switch level {
	case "raid1", "raid4", "raid5", "raid6", "raid10":
		return true
	}
	return false
}

// Request is one change. Which fields are used depends on Action.
type Request struct {
	Action string   `json:"action"`
	Array  string   `json:"array,omitempty"`
	Member string   `json:"member,omitempty"` // kernel name of a member
	Disks  []string `json:"disks,omitempty"`  // Disk.ID
	Spare  string   `json:"spare,omitempty"`  // existing spare for replace
	// Erase allows deleting old content of Disks.
	Erase bool `json:"erase,omitempty"`
	// Confirm repeats the array name for deleting it.
	Confirm     string `json:"confirm,omitempty"`
	Level       string `json:"level,omitempty"`
	SpareDisks  int    `json:"spare_disks,omitempty"` // create: how many of Disks
	RaidDevices int    `json:"raid_devices,omitempty"`
	Bitmap      bool   `json:"bitmap,omitempty"`
	SpeedMin    int64  `json:"speed_min,omitempty"` // 0 = system default
	SpeedMax    int64  `json:"speed_max,omitempty"`
}

const taskKind = "raid"

type step func(t *tasks.Task) error

// Start checks r and runs it as a background task.
func (m *Manager) Start(ctx context.Context, r Request) (*tasks.Task, error) {
	title, _, err := m.plan(ctx, r)
	if err != nil {
		return nil, err
	}
	t, err := m.tasks.Start(taskKind, title, func(t *tasks.Task) error {
		// Check again: another task may have finished in between.
		_, do, err := m.plan(t.Context(), r)
		if err != nil {
			return err
		}
		return do(t)
	})
	if err != nil {
		return nil, valid.Errorf("%s", err.Error())
	}
	return t, nil
}

func (m *Manager) mdadm(t *tasks.Task, args ...string) error {
	err := t.Exec([]string{"LC_ALL=C"}, "mdadm", args...)
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil // succeeded, but left a helper running (reshape)
	}
	return err
}

func (st *state) pick(ids []string, erase bool) ([]Disk, error) {
	var out []Disk
	seen := map[string]bool{}
	for _, id := range ids {
		var d *Disk
		for i := range st.disks {
			if st.disks[i].ID == id {
				d = &st.disks[i]
			}
		}
		name, _, _ := strings.Cut(id, "|")
		if d == nil {
			return nil, valid.Errorf("disk %s has changed since the page was loaded - reload and select it again", name)
		}
		if !d.Free {
			return nil, valid.Errorf("/dev/%s cannot be used: %s", d.Name, d.Reason)
		}
		if seen[d.Name] {
			return nil, valid.Errorf("/dev/%s is selected twice", d.Name)
		}
		for _, p := range d.parts {
			if seen[p] {
				return nil, valid.Errorf("/dev/%s is a partition of /dev/%s - select only one of them", p, d.Name)
			}
		}
		if d.Content != "" && d.Array == "" && !erase {
			return nil, valid.Errorf("/dev/%s is not empty (%s) - confirm that it may be erased", d.Name, d.Content)
		}
		seen[d.Name] = true
		out = append(out, *d)
	}
	for _, d := range out {
		for _, p := range d.parts {
			if seen[p] {
				return nil, valid.Errorf("/dev/%s is a partition of /dev/%s - select only one of them", p, d.Name)
			}
		}
	}
	return out, nil
}

// wipe removes old signatures so nothing recognizes the disk any more.
func wipe(t *tasks.Task, d Disk) error {
	if d.Content == "" {
		return nil
	}
	for _, p := range append(append([]string{}, d.parts...), d.Name) {
		// Without -f, wipefs refuses disks the kernel is using.
		if err := t.Exec(nil, "wipefs", "-a", "/dev/"+p); err != nil {
			return err
		}
	}
	return nil
}

// addDisk adds d as a spare or missing disk. A former member is erased if it
// cannot continue, unless keep is set.
func (m *Manager) addDisk(t *tasks.Task, a string, d Disk, keep bool) error {
	md, dev := "/dev/"+a, "/dev/"+d.Name
	if d.Array == a {
		t.Logf("%s was a member of %s before, trying to continue where it left off.", dev, md)
		if m.mdadm(t, "--manage", md, "--re-add", dev) == nil {
			return nil
		}
		if keep {
			return fmt.Errorf("%s may hold the only copy of some data of %s, so it is not erased", dev, md)
		}
		t.Logf("Not possible, it is added like a new disk and rebuilt completely.")
	}
	if err := wipe(t, d); err != nil {
		return err
	}
	return m.mdadm(t, "--manage", md, "--add", dev)
}

func (m *Manager) removeMember(t *tasks.Task, a string, mem Member) error {
	md, dev := "/dev/"+a, "/dev/"+mem.Name
	if _, err := os.Stat(filepath.Join(m.DevRoot, mem.Name)); err != nil && !m.Demo {
		// The disk is already unplugged.
		_ = m.mdadm(t, "--manage", md, "--fail", "detached")
		return m.mdadm(t, "--manage", md, "--remove", "detached")
	}
	if mem.State != "faulty" && mem.State != "spare" {
		if err := m.mdadm(t, "--manage", md, "--fail", dev); err != nil {
			return err
		}
	}
	// The kernel needs a moment to let go of a disk that was just failed.
	var err error
	for i := 0; i < 10; i++ {
		if err = m.mdadm(t, "--manage", md, "--remove", dev); err == nil {
			return nil
		}
		select {
		case <-t.Context().Done():
			return err
		case <-time.After(m.retry):
		}
	}
	return err
}

// saveConf records (or forgets) an array in mdadm.conf, so it keeps its
// name at boot.
func (m *Manager) saveConf(t *tasks.Task, uuid, line string, drop bool) error {
	t.Section("Updating " + m.Conf)
	if m.Demo {
		t.Logf("(demo) not changed")
		return nil
	}
	changed, err := m.updateConf(uuid, line, drop)
	if err != nil {
		return err
	}
	if !changed {
		t.Logf("No change needed.")
		return nil
	}
	t.Logf("Saved, a backup of the old file is kept next to it.")
	if m.HasTool("update-initramfs") {
		return t.Exec([]string{"LC_ALL=C"}, "update-initramfs", "-u")
	}
	return nil
}

func (st *state) uuid(array string) string {
	for u, a := range uuids(st.nodes, st.arrays) {
		if a == array {
			return u
		}
	}
	return ""
}

func names(ds []Disk) string {
	s := make([]string, len(ds))
	for i, d := range ds {
		s[i] = "/dev/" + d.Name
	}
	return strings.Join(s, ", ")
}

// plan validates r against the current state and returns what to do.
func (m *Manager) plan(ctx context.Context, r Request) (string, step, error) {
	bad := func(format string, args ...any) (string, step, error) {
		return "", nil, valid.Errorf(format, args...)
	}
	if !m.HasTool("mdadm") {
		return bad("mdadm is not installed on the host")
	}
	st, err := m.state(ctx)
	if err != nil {
		return "", nil, err
	}
	switch r.Action {
	case "create":
		return m.planCreate(st, r)
	case "assemble":
		return "Search for existing RAID arrays", func(t *tasks.Task) error {
			return m.mdadm(t, "--assemble", "--scan", "--verbose")
		}, nil
	}

	var a *Array
	for i := range st.arrays {
		if st.arrays[i].Name == r.Array {
			a = &st.arrays[i]
		}
	}
	if a == nil {
		return "", nil, &valid.NotFound{What: "array " + r.Array}
	}
	md := "/dev/" + a.Name
	active := a.State == "active"
	idle := a.SyncAction == ""
	healthy := a.ActiveDisks == a.RaidDisks
	member := func(name string) *Member {
		for i := range a.Members {
			if a.Members[i].Name == name {
				return &a.Members[i]
			}
		}
		return nil
	}
	simple := func(title string, args ...string) (string, step, error) {
		return title, func(t *tasks.Task) error { return m.mdadm(t, args...) }, nil
	}
	if !active {
		switch r.Action {
		case "run", "stop", "delete":
		default:
			return bad("%s is not running - start it first", md)
		}
	}

	switch r.Action {
	case "add":
		if !redundant(a.Level) {
			return bad("%s arrays have no spare disks", a.Level)
		}
		if dead(a) {
			return bad("%s has failed - adding disks now could destroy the remaining data", md)
		}
		ds, err := st.pick(r.Disks, r.Erase)
		if err != nil {
			return "", nil, err
		}
		if len(ds) == 0 {
			return bad("select at least one disk")
		}
		if err := m.fits(a.Name, ds, r.Erase); err != nil {
			return "", nil, err
		}
		// Two missing disks of a raid10 may be both copies of the same data.
		keep := a.Level == "raid10" && a.RaidDisks-a.ActiveDisks > 1
		return "Add " + names(ds) + " to " + md, func(t *tasks.Task) error {
			for _, d := range ds {
				if err := m.addDisk(t, a.Name, d, keep); err != nil {
					return err
				}
			}
			return nil
		}, nil

	case "remove":
		mem := member(r.Member)
		if mem == nil {
			return "", nil, &valid.NotFound{What: "member " + r.Member}
		}
		if !redundant(a.Level) {
			return bad("%s has no redundancy, no disk can be removed", a.Level)
		}
		switch mem.State {
		case "faulty", "spare", "rebuilding", "replacement":
		default:
			if redundancy(a) < 1 {
				return bad("%s has no redundancy left - removing /dev/%s would destroy the array", md, mem.Name)
			}
		}
		return "Remove /dev/" + mem.Name + " from " + md, func(t *tasks.Task) error {
			return m.removeMember(t, a.Name, *mem)
		}, nil

	case "replace":
		mem := member(r.Member)
		if mem == nil {
			return "", nil, &valid.NotFound{What: "member " + r.Member}
		}
		if !redundant(a.Level) {
			return bad("disks of %s arrays cannot be replaced while running", a.Level)
		}
		if mem.State != "active" && mem.State != "write-mostly" {
			return bad("/dev/%s is not active - remove it and add a new disk", mem.Name)
		}
		if !healthy || !idle {
			return bad("%s must be complete and idle first - a new disk would now go to the missing slot", md)
		}
		with, title := "", "Replace /dev/"+mem.Name+" in "+md
		var ds []Disk
		if r.Spare != "" {
			sp := member(r.Spare)
			if sp == nil || sp.State != "spare" {
				return bad("/dev/%s is not a spare of %s", r.Spare, md)
			}
			with = sp.Name
		} else {
			if ds, err = st.pick(r.Disks, r.Erase); err != nil {
				return "", nil, err
			}
			if len(ds) != 1 {
				return bad("select one new disk")
			}
			if err := m.fits(a.Name, ds, r.Erase); err != nil {
				return "", nil, err
			}
			with = ds[0].Name
		}
		return title + " with /dev/" + with, func(t *tasks.Task) error {
			for _, d := range ds {
				if err := m.addDisk(t, a.Name, d, false); err != nil {
					return err
				}
			}
			if err := m.mdadm(t, "--manage", md, "--replace", "/dev/"+mem.Name, "--with", "/dev/"+with); err != nil {
				return err
			}
			t.Logf("The data is being copied. /dev/%s stays in use until then and is marked faulty afterwards; remove it then.", mem.Name)
			return nil
		}, nil

	case "check", "repair":
		if !redundant(a.Level) {
			return bad("%s has no redundancy to check", a.Level)
		}
		if !idle || !healthy {
			return bad("%s must be complete and idle first", md)
		}
		return simple(map[string]string{"check": "Check ", "repair": "Repair "}[r.Action]+md, "--action="+r.Action, md)

	case "idle":
		if !strings.HasPrefix(a.SyncAction, "check") && !strings.HasPrefix(a.SyncAction, "repair") {
			return bad("no check is running on %s", md)
		}
		return simple("Stop the check of "+md, "--action=idle", md)

	case "grow":
		n := r.RaidDevices
		if !redundant(a.Level) {
			return bad("%s arrays cannot be extended here", a.Level)
		}
		if n < 2 || n == a.RaidDisks || n > 256 {
			return bad("invalid number of disks")
		}
		if !idle {
			return bad("%s must be idle first", md)
		}
		if n < a.RaidDisks {
			if a.Level != "raid1" || n < a.ActiveDisks {
				return bad("%s cannot be reduced to %d disks", md, n)
			}
		} else {
			if !healthy {
				return bad("%s must be complete first - add the missing disk", md)
			}
			spares := 0
			for _, mem := range a.Members {
				if mem.State == "spare" {
					spares++
				}
			}
			if spares < n-a.RaidDisks {
				return bad("%d spare disks are needed, %s has %d - add disks first", n-a.RaidDisks, md, spares)
			}
		}
		uuid := st.uuid(a.Name)
		return fmt.Sprintf("Change %s to %d disks", md, n), func(t *tasks.Task) error {
			if err := m.mdadm(t, "--grow", md, "--raid-devices="+strconv.Itoa(n)); err != nil {
				return err
			}
			return m.saveConf(t, uuid, "", false)
		}, nil

	case "grow-size":
		if !redundant(a.Level) {
			return bad("not possible with %s", a.Level)
		}
		if !idle || !healthy {
			return bad("%s must be complete and idle first", md)
		}
		return simple("Use the full disk size on "+md, "--grow", md, "--size=max")

	case "resize-fs":
		n := find(st.nodes, a.Name)
		if n == nil || !resizable(n) {
			return bad("no file system on %s that can be extended here", md)
		}
		if strings.HasPrefix(a.SyncAction, "reshape") {
			return bad("wait until the reshape of %s has finished", md)
		}
		cmd := map[string][]string{
			"ext4":        {"resize2fs", md},
			"xfs":         {"xfs_growfs", n.Mount},
			"btrfs":       {"btrfs", "filesystem", "resize", "max", n.Mount},
			"LVM2_member": {"pvresize", md},
		}[n.FSType]
		return "Extend the file system on " + md, func(t *tasks.Task) error {
			return t.Exec(nil, cmd[0], cmd[1:]...)
		}, nil

	case "bitmap":
		if !redundant(a.Level) || !idle {
			return bad("%s must be a redundant, idle array", md)
		}
		v := "none"
		if r.Bitmap {
			v = "internal"
		}
		return simple("Set the write-intent bitmap of "+md+" to "+v, "--grow", md, "--bitmap="+v)

	case "speed":
		if !redundant(a.Level) {
			return bad("%s arrays are never rebuilt", a.Level)
		}
		for _, v := range []int64{r.SpeedMin, r.SpeedMax} {
			if v < 0 || v > 100_000_000 {
				return bad("invalid speed")
			}
		}
		if r.SpeedMin > 0 && r.SpeedMax > 0 && r.SpeedMin > r.SpeedMax {
			return bad("the minimum speed is higher than the maximum")
		}
		return "Set the rebuild speed of " + md, func(t *tasks.Task) error {
			return m.setSpeed(t, a.Name, r.SpeedMin, r.SpeedMax)
		}, nil

	case "readwrite":
		return simple("Make "+md+" writable", "--readwrite", md)

	case "run":
		if active {
			return bad("%s is already running", md)
		}
		return simple("Start "+md, "--run", md)

	case "stop", "delete":
		n := find(st.nodes, a.Name)
		if n != nil {
			if u := arrayUse(n); u != "" {
				return bad("%s is %s - unmount it on the host first", md, u)
			}
		}
		if r.Action == "stop" {
			return simple("Stop "+md, "--stop", md)
		}
		if r.Confirm != a.Name {
			return bad("type %s to confirm", a.Name)
		}
		uuid := st.uuid(a.Name)
		return "Delete " + md, func(t *tasks.Task) error {
			if err := m.mdadm(t, "--stop", md); err != nil {
				return err
			}
			var failed []string
			for _, mem := range a.Members {
				if err := m.mdadm(t, "--zero-superblock", "/dev/"+mem.Name); err != nil {
					failed = append(failed, "/dev/"+mem.Name)
				}
			}
			if err := m.saveConf(t, uuid, "", true); err != nil {
				return err
			}
			m.warnFstab(t, md, n)
			if len(failed) > 0 {
				return fmt.Errorf("the array is stopped, but %s could not be cleared", strings.Join(failed, ", "))
			}
			return nil
		}, nil
	}
	return bad("unknown action %q", r.Action)
}

// fits checks the size of new members.
func (m *Manager) fits(array string, ds []Disk, erase bool) error {
	need := m.sysInt(array, "component_size") * 1024
	for _, d := range ds {
		if d.SizeBytes < need {
			return valid.Errorf("/dev/%s is too small: %d bytes, the array needs %d", d.Name, d.SizeBytes, need)
		}
		// Only a former member of this very array may skip the question.
		if d.Content != "" && d.Array != array && !erase {
			return valid.Errorf("/dev/%s is not empty (%s) - confirm that it may be erased", d.Name, d.Content)
		}
	}
	return nil
}

func (m *Manager) setSpeed(t *tasks.Task, array string, lo, hi int64) error {
	str := func(v int64) string {
		if v == 0 {
			return "system"
		}
		return strconv.FormatInt(v, 10)
	}
	write := func(file, v string) error {
		p := m.md(array, file)
		t.Logf("$ echo %s > %s", v, p)
		if m.Demo {
			return nil
		}
		return os.WriteFile(p, []byte(v), 0o644)
	}
	// The kernel refuses min > max at any moment, so reset min first.
	if err := write("sync_speed_min", "system"); err != nil {
		return err
	}
	if err := write("sync_speed_max", str(hi)); err != nil {
		return err
	}
	if lo > 0 {
		if err := write("sync_speed_min", str(lo)); err != nil {
			return err
		}
	}
	t.Logf("Applies until the next reboot of the host.")
	return nil
}

// warnFstab points out a leftover mount, which can stop the host from booting.
func (m *Manager) warnFstab(t *tasks.Task, md string, n *node) {
	data, _ := os.ReadFile(m.Fstab)
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if f[0] == md || (n != nil && n.UUID != "" && strings.Contains(f[0], n.UUID)) {
			t.Logf("W: %s still mounts this array. Remove the line, or the host may not boot: %s", m.Fstab, l)
		}
	}
}

var minDisks = map[string]int{"raid0": 2, "raid1": 2, "raid5": 3, "raid6": 4, "raid10": 2}

func (m *Manager) planCreate(st *state, r Request) (string, step, error) {
	need, ok := minDisks[r.Level]
	if !ok {
		return "", nil, valid.Errorf("unknown RAID level %q", r.Level)
	}
	ds, err := st.pick(r.Disks, r.Erase)
	if err != nil {
		return "", nil, err
	}
	for _, d := range ds {
		if d.Content != "" && !r.Erase {
			return "", nil, valid.Errorf("/dev/%s is not empty (%s) - confirm that it may be erased", d.Name, d.Content)
		}
	}
	if r.SpareDisks < 0 || (r.SpareDisks > 0 && !redundant(r.Level)) {
		return "", nil, valid.Errorf("%s has no spare disks", r.Level)
	}
	n := len(ds) - r.SpareDisks
	if n < need {
		return "", nil, valid.Errorf("%s needs at least %d disks", r.Level, need)
	}
	used := map[string]bool{}
	for _, a := range st.arrays {
		used[a.Name] = true
	}
	name := ""
	for i := 0; name == ""; i++ {
		if c := "md" + strconv.Itoa(i); !used[c] {
			name = c
		}
	}
	md := "/dev/" + name
	return "Create " + md + " (" + r.Level + ") from " + names(ds), func(t *tasks.Task) error {
		for _, d := range ds {
			if err := wipe(t, d); err != nil {
				return err
			}
		}
		args := []string{"--create", md, "--run", "--metadata=1.2", "--level=" + strings.TrimPrefix(r.Level, "raid"), "--raid-devices=" + strconv.Itoa(n)}
		if r.SpareDisks > 0 {
			args = append(args, "--spare-devices="+strconv.Itoa(r.SpareDisks))
		}
		if redundant(r.Level) {
			args = append(args, "--bitmap=internal")
		}
		for _, d := range ds {
			args = append(args, "/dev/"+d.Name)
		}
		if err := m.mdadm(t, args...); err != nil {
			return err
		}
		out, err := m.run.Run(t.Context(), "", "mdadm", "--detail", "--export", md)
		if err != nil {
			return fmt.Errorf("the array was created, but reading it failed: %w", err)
		}
		uuid := ""
		for _, l := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(l, "MD_UUID="); ok {
				uuid = strings.TrimSpace(v)
			}
		}
		return m.saveConf(t, uuid, "ARRAY "+md+" metadata=1.2 UUID="+uuid, false)
	}, nil
}

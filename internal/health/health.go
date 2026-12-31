// Package health rates the state of the system: every finding becomes one
// check with a status, an explanation and - if something is wrong - a hint
// what to do. Collecting the data is up to the caller.
package health

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Phydran6/LocoStor/internal/raid"
	"github.com/Phydran6/LocoStor/internal/smart"
	"github.com/Phydran6/LocoStor/internal/smb"
	"github.com/Phydran6/LocoStor/internal/sysinfo"
	"github.com/Phydran6/LocoStor/internal/system"
)

// Check states.
const (
	OK       = "ok"
	Info     = "info"    // nothing wrong, but worth knowing (not in use, asleep)
	Unknown  = "unknown" // could not be checked
	Warning  = "warning"
	Critical = "critical"
)

// Groups in display order.
const (
	Storage  = "Storage"
	Shares   = "Shares and services"
	System   = "System"
	HostName = "Proxmox host"
)

// Check is one finding.
type Check struct {
	Group  string `json:"group"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"` // what to do about it
	Link   string `json:"link,omitempty"` // page of the web UI
}

// Report is the result of a health check.
type Report struct {
	// Status is the worst state: ok, warning or critical. Checks that
	// could not run do not change it, but are counted.
	Status    string         `json:"status"`
	CheckedAt time.Time      `json:"checked_at"`
	Counts    map[string]int `json:"counts"`
	Checks    []Check        `json:"checks"`
}

// NewReport summarizes checks.
func NewReport(at time.Time, checks []Check) Report {
	r := Report{Status: OK, CheckedAt: at, Checks: checks,
		Counts: map[string]int{OK: 0, Info: 0, Unknown: 0, Warning: 0, Critical: 0}}
	if checks == nil {
		r.Checks = []Check{}
	}
	for _, c := range checks {
		r.Counts[c.Status]++
	}
	switch {
	case r.Counts[Critical] > 0:
		r.Status = Critical
	case r.Counts[Warning] > 0:
		r.Status = Warning
	}
	return r
}

// RAID rates the md arrays.
func RAID(arrays []raid.Array, err error) []Check {
	const link = "/raid"
	if err != nil {
		return []Check{{Storage, "RAID", Unknown, "The arrays could not be read: " + err.Error(), "", link}}
	}
	if len(arrays) == 0 {
		return []Check{{Storage, "RAID", Info, "No arrays found", "", link}}
	}
	checks := []Check{}
	for _, a := range arrays {
		c := Check{Group: Storage, Name: "RAID " + a.Name, Status: OK, Link: link,
			Detail: fmt.Sprintf("%s, %d of %d disks active", a.Level, a.ActiveDisks, a.RaidDisks)}
		if a.Progress >= 0 && a.SyncAction != "" {
			c.Detail += fmt.Sprintf(", %s %.1f%%", a.SyncAction, a.Progress)
		}
		switch a.Health {
		case "ok":
		case "rebuilding":
			c.Status, c.Hint = Warning, "Wait until the rebuild is finished and do not remove any disk."
		case "degraded":
			c.Status, c.Hint = Critical, "A disk is missing. Replace it soon."
		case "failed":
			c.Status, c.Hint = Critical, "Too many disks are missing. Check the cables and disks before changing anything."
		default:
			c.Status, c.Hint = Warning, "The array is "+a.Health+". Start it if it should be in use."
		}
		checks = append(checks, c)
	}
	return checks
}

// Disks rates the SMART data. maxTemp is the temperature limit in °C
// (0 = not checked).
func Disks(disks []smart.Disk, err error, maxTemp int) []Check {
	const link = "/smart"
	if err != nil {
		return []Check{{Storage, "Disks (SMART)", Unknown, "SMART could not be read: " + err.Error(), "", link}}
	}
	if len(disks) == 0 {
		return []Check{{Storage, "Disks (SMART)", Info, "No disks with SMART found", "", link}}
	}
	checks := []Check{}
	for _, d := range disks {
		c := Check{Group: Storage, Name: "Disk " + d.Device, Link: link}
		parts := []string{}
		if m := strings.TrimSpace(d.Model); m != "" {
			parts = append(parts, m)
		}
		if d.Temperature != nil {
			parts = append(parts, fmt.Sprintf("%d °C", *d.Temperature))
		}
		switch d.Health {
		case "ok":
			c.Status = OK
		case "warning":
			c.Status, c.Hint = Warning, "Watch this disk and make sure there is a backup."
		case "failed":
			c.Status, c.Hint = Critical, "Back up the data and replace the disk."
		case "standby":
			c.Status = Info
			parts = append(parts, "asleep, not woken up for the check")
		default:
			c.Status = Unknown
			parts = append(parts, "no SMART result")
		}
		if d.Health != "ok" && d.Health != "standby" {
			for _, v := range []struct {
				n    *int64
				what string
			}{{d.Reallocated, "reallocated sectors"}, {d.Pending, "pending sectors"}, {d.Uncorrectable, "uncorrectable sectors"}, {d.MediaErrors, "media errors"}} {
				if v.n != nil && *v.n > 0 {
					parts = append(parts, fmt.Sprintf("%d %s", *v.n, v.what))
				}
			}
			if d.PercentUsed != nil && *d.PercentUsed >= 90 {
				parts = append(parts, fmt.Sprintf("%d%% of the rated life used", *d.PercentUsed))
			}
			parts = append(parts, d.Messages...)
		}
		if maxTemp > 0 && d.Temperature != nil && *d.Temperature >= maxTemp && c.Status != Critical {
			c.Status = Warning
			c.Hint = strings.TrimSpace(c.Hint + fmt.Sprintf(" The disk is too hot (limit %d °C). Check the cooling.", maxTemp))
		}
		c.Detail = strings.Join(parts, ", ")
		checks = append(checks, c)
	}
	return checks
}

// fullCritical is the fill level that is critical regardless of the limit.
const fullCritical = 98

// Space rates the filesystems. limit is the fill level in percent that
// counts as a warning (0 = default).
func Space(list []sysinfo.Filesystem, limit int) []Check {
	if limit <= 0 {
		limit = 90
	}
	checks := []Check{}
	for _, fs := range list {
		if fs.Size <= 0 {
			continue
		}
		used := int(fs.Used * 100 / fs.Size)
		c := Check{Group: Storage, Name: "Free space on " + fs.Mount, Status: OK, Link: "/",
			Detail: fmt.Sprintf("%d%% used, %.1f GiB free", used, float64(fs.Avail)/(1<<30))}
		switch {
		case used >= fullCritical:
			c.Status, c.Hint = Critical, "Almost no space left. Delete or move data now."
		case used >= limit:
			c.Status, c.Hint = Warning, fmt.Sprintf("More than %d%% used. Free up space or add storage.", limit)
		}
		checks = append(checks, c)
	}
	return checks
}

// Memory rates the available memory.
func Memory(total, available int64) []Check {
	if total <= 0 {
		return []Check{{System, "Memory", Unknown, "The memory usage could not be read", "", "/"}}
	}
	free := available * 100 / total
	c := Check{Group: System, Name: "Memory", Status: OK, Link: "/", Detail: fmt.Sprintf("%d%% available", free)}
	switch {
	case free < 3:
		c.Status, c.Hint = Critical, "Give the container more memory in Proxmox."
	case free < 10:
		c.Status, c.Hint = Warning, "Give the container more memory in Proxmox."
	}
	return []Check{c}
}

// Service rates a service that is needed while it offers shares.
func Service(group, name, state string, shares int, link string) Check {
	c := Check{Group: group, Name: name, Status: OK, Link: link, Detail: fmt.Sprintf("%s, %d shared", state, shares)}
	switch {
	case state == "active":
	case state == "unknown" || state == "":
		c.Status, c.Detail = Unknown, "The service state could not be read"
	case state == "failed":
		c.Status, c.Hint = Critical, "The service crashed. See its log: journalctl -u "+name
	case shares == 0:
		c.Status, c.Detail = Info, "Not running, nothing is shared"
	case state == "activating" || state == "reloading":
		c.Status, c.Hint = Warning, "The service is starting. Check again in a moment."
	default:
		c.Status, c.Hint = Critical, "Shares are set up, but the service is not running. See its log: journalctl -u "+name
	}
	return c
}

// Folders rates the shared folders. problems holds one line per problem.
func Folders(group, name string, count int, problems []string, link string) []Check {
	if count == 0 {
		return nil
	}
	c := Check{Group: group, Name: name, Status: OK, Link: link, Detail: fmt.Sprintf("%d checked", count)}
	if len(problems) > 0 {
		c.Status, c.Detail = Warning, strings.Join(problems, "; ")
		c.Hint = "Open the share and correct the folder or its permissions."
	}
	return []Check{c}
}

// Users rates the Samba users. Disabled users are fine, but a missing
// Linux account keeps a user from logging in.
func Users(group string, users []smb.User, err error) Check {
	c := Check{Group: group, Name: "SMB users", Status: OK, Link: "/smb/users"}
	if err != nil {
		c.Status, c.Detail = Unknown, err.Error()
		return c
	}
	var broken []string
	for _, u := range users {
		if !u.LinuxAccount && !u.Disabled {
			broken = append(broken, u.Name)
		}
	}
	c.Detail = fmt.Sprintf("%d set up", len(users))
	if len(broken) > 0 {
		c.Status, c.Hint = Warning, "Use \"Repair\" in the user list."
		c.Detail = "Cannot log in, the Linux account is missing: " + strings.Join(broken, ", ")
	}
	return c
}

// Updates rates the pending operating system updates.
func Updates(group string, s system.Status) []Check {
	const link = "/update"
	if !s.Available {
		return nil
	}
	c := Check{Group: group, Name: "System updates", Status: OK, Link: link, Detail: "Up to date"}
	switch {
	case s.Security > 0:
		c.Status, c.Hint = Warning, "Install the updates on the Update page."
		c.Detail = fmt.Sprintf("%d updates pending, %d of them security updates", len(s.Packages), s.Security)
	case s.Error != "":
		c.Status, c.Detail = Unknown, "The last check failed: "+s.Error
	case s.CheckedAt.IsZero():
		c.Status, c.Detail = Unknown, "Not checked yet"
	case len(s.Packages) > 0:
		c.Status, c.Detail = Info, fmt.Sprintf("%d updates pending", len(s.Packages))
	}
	checks := []Check{c}
	if s.RebootRequired {
		checks = append(checks, Check{group, "Restart", Warning, "Installed updates need a restart", "Restart when nobody is using the shares.", link})
	}
	return checks
}

// Certificate rates the HTTPS certificate file.
func Certificate(path string, now time.Time) Check {
	c := Check{Group: System, Name: "HTTPS certificate", Status: OK, Link: "/settings"}
	data, err := os.ReadFile(path)
	if err != nil {
		c.Status, c.Detail = Unknown, err.Error()
		return c
	}
	block, _ := pem.Decode(data)
	if block == nil {
		c.Status, c.Detail = Unknown, path+" is not a PEM certificate"
		return c
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		c.Status, c.Detail = Unknown, err.Error()
		return c
	}
	c.Detail = "Valid until " + cert.NotAfter.Format("2006-01-02")
	switch {
	case now.After(cert.NotAfter):
		c.Status, c.Detail = Critical, "Expired on "+cert.NotAfter.Format("2006-01-02")
		c.Hint = "Renew the certificate."
	case now.Add(14 * 24 * time.Hour).After(cert.NotAfter):
		c.Status, c.Hint = Warning, "Renew the certificate soon."
	}
	return c
}

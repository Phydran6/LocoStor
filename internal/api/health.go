package api

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Phydran6/LocoStor/internal/directory"
	"github.com/Phydran6/LocoStor/internal/health"
	"github.com/Phydran6/LocoStor/internal/nfs"
	"github.com/Phydran6/LocoStor/internal/smb"
	"github.com/Phydran6/LocoStor/internal/system"
)

// health runs all checks. With ?refresh=1 the disks are read again instead
// of using the cached SMART data.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	refresh := r.URL.Query().Get("refresh") == "1"
	parts := []func(context.Context) []health.Check{
		func(ctx context.Context) []health.Check { return s.healthStorage(ctx, refresh) },
		s.healthShares,
		s.healthSystem,
		s.healthHost,
	}
	results := make([][]health.Check, len(parts))
	var wg sync.WaitGroup
	for i, part := range parts {
		wg.Go(func() { results[i] = part(ctx) })
	}
	wg.Wait()
	checks := []health.Check{}
	for _, r := range results {
		checks = append(checks, r...)
	}
	writeJSON(w, http.StatusOK, health.NewReport(time.Now(), checks))
}

func (s *Server) healthStorage(ctx context.Context, refresh bool) []health.Check {
	limits := s.Notify.Events()
	arrays, err := s.RAID()
	checks := health.RAID(arrays, err)
	disks, _, err := s.SMART.Disks(ctx, refresh)
	checks = append(checks, health.Disks(disks, err, limits.Temperature)...)
	return append(checks, health.Space(s.SysInfo().Filesystems, limits.Space)...)
}

func (s *Server) healthShares(ctx context.Context) []health.Check {
	checks := []health.Check{}
	unreadable := func(name, link string, err error) {
		checks = append(checks, health.Check{Group: health.Shares, Name: name, Status: health.Unknown, Detail: err.Error(), Link: link})
	}

	net := s.Network.Info(ctx)
	if net.Installed {
		checks = append(checks, health.Service(health.Shares, "smbd", net.Services["smbd"], len(net.Shares), "/smb/shares"))
	}
	if shares, err := s.SMB.Shares(); err != nil {
		unreadable("SMB folders", "/smb/shares", err)
	} else {
		n, problems := shareProblems(shares)
		checks = append(checks, health.Folders(health.Shares, "SMB folders", n, problems, "/smb/shares")...)
	}
	if net.Installed {
		users, err := s.Users.Users(ctx)
		checks = append(checks, health.Users(health.Shares, users, err))
	}

	if exports, err := s.NFS.Exports(); err != nil {
		unreadable("NFS folders", "/nfs", err)
	} else {
		n := 0
		var problems []string
		for _, e := range exports {
			if !e.Enabled {
				continue
			}
			n++
			if fi, err := os.Stat(e.Path); !s.Demo && (err != nil || !fi.IsDir()) {
				problems = append(problems, "the folder "+e.Path+" does not exist")
			}
		}
		checks = append(checks, health.Service(health.Shares, nfs.Service, s.NFS.Status(ctx)[nfs.Service], n, "/nfs"))
		checks = append(checks, health.Folders(health.Shares, "NFS folders", n, problems, "/nfs")...)
	}

	if d := s.Directory.Status(ctx); d.Settings.Mode != directory.ModeNone {
		c := health.Check{Group: health.Shares, Name: "AD / LDAP", Status: health.OK, Detail: d.Detail, Link: "/integrations/directory"}
		if !d.Connected {
			c.Status, c.Hint = health.Critical, "Domain accounts cannot log in. Check the connection to the directory server."
		}
		checks = append(checks, c)
	}
	return checks
}

// shareProblems returns the number of enabled shares and what is wrong
// with their folders.
func shareProblems(shares []smb.Share) (int, []string) {
	n := 0
	var problems []string
	for _, sh := range shares {
		if !sh.Enabled {
			continue
		}
		n++
		for _, w := range sh.Warnings {
			problems = append(problems, sh.Name+": "+w)
		}
	}
	return n, problems
}

func (s *Server) healthSystem(ctx context.Context) []health.Check {
	info := s.SysInfo()
	checks := health.Memory(info.MemTotal, info.MemAvailable)

	upd := s.Updater.Status(ctx)
	c := health.Check{Group: health.System, Name: "LocoStor", Status: health.OK, Detail: "Version " + s.Version, Link: "/update"}
	switch {
	case upd.UpdateAvailable:
		c.Status, c.Detail = health.Info, "Version "+s.Version+", "+upd.Latest+" is available"
	case upd.Error != "":
		c.Status, c.Detail = health.Unknown, "The update check failed: "+upd.Error
	}
	checks = append(checks, c)

	maint := s.Maintenance.Status()
	checks = append(checks, health.Updates(health.System, maint.System)...)
	if maint.Last != nil && maint.Running == "" {
		c := health.Check{Group: health.System, Name: "Patch automation", Status: health.OK, Link: "/update",
			Detail: "Last run " + maint.Last.Started.Format("2006-01-02 15:04")}
		if !maint.Last.OK {
			c.Status, c.Detail, c.Hint = health.Warning, c.Detail+" failed", "See the log of the run on the Update page."
		}
		checks = append(checks, c)
	}
	if s.TLSCert != "" {
		checks = append(checks, health.Certificate(s.TLSCert, time.Now()))
	}

	n := health.Check{Group: health.System, Name: "Notifications", Status: health.OK, Detail: "Set up", Link: "/integrations/notifications"}
	if !s.Notify.Configured() {
		n.Status, n.Detail = health.Info, "Not set up, so nobody is told about problems"
	}
	return append(checks, n)
}

func (s *Server) healthHost(ctx context.Context) []health.Check {
	agent := health.Check{Group: health.HostName, Name: "Host agent", Status: health.OK, Link: "/update"}
	if !s.HostClient.Available() {
		agent.Status, agent.Detail = health.Info, "The Proxmox host is not connected"
		return []health.Check{agent}
	}
	info, err := s.HostClient.Info(ctx)
	if err != nil {
		agent.Status, agent.Detail = health.Warning, "Not responding: "+err.Error()
		agent.Hint = "Restart it on the Proxmox host: systemctl restart locostor-host"
		return []health.Check{agent}
	}
	agent.Detail = info.Hostname + ", version " + info.Version
	if info.Version != s.Version {
		agent.Status = health.Warning
		agent.Detail += " (LocoStor: " + s.Version + ")"
		agent.Hint = "Update the host agent on the Update page, otherwise functions and fixes may be missing on the host."
	}
	checks := []health.Check{agent}

	// get reads one part of the host; a failure becomes a check itself.
	get := func(name, path, link string, out any) bool {
		if err := s.HostClient.Do(ctx, http.MethodGet, path, nil, out); err != nil {
			checks = append(checks, health.Check{Group: health.HostName, Name: name, Status: health.Unknown, Detail: err.Error(), Link: link})
			return false
		}
		return true
	}
	if info.Samba {
		var scan smb.HostScan
		if get("SMB folders", "/smb/shares", "/smb/shares", &scan) {
			shares := []smb.Share{}
			for _, sh := range scan.Shares {
				// Printer sections have a spool folder, but share no files.
				if n := strings.ToLower(sh.Name); sh.Path != "" && n != "printers" && n != "print$" {
					shares = append(shares, sh.Share)
				}
			}
			n, problems := shareProblems(shares)
			checks = append(checks, health.Service(health.HostName, "smbd", info.Services["smbd"], n, "/smb/shares"))
			checks = append(checks, health.Folders(health.HostName, "SMB folders", n, problems, "/smb/shares")...)
		}
		var users []smb.User
		if get("SMB users", "/smb/users", "/smb/users", &users) {
			checks = append(checks, health.Users(health.HostName, users, nil))
		}
	}
	if info.NFS {
		var scan nfs.KernelScan
		if get("nfs-server", "/nfs/exports", "/nfs", &scan) {
			checks = append(checks, health.Service(health.HostName, "nfs-server", info.Services["nfs-server"], len(scan.Exports), "/nfs"))
		}
	}
	if info.HasFeature("system-updates") {
		var st system.Status
		if get("System updates", "/system/updates", "/update", &st) {
			checks = append(checks, health.Updates(health.HostName, st)...)
		}
	}
	return checks
}

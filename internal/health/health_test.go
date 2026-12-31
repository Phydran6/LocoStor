package health

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Phydran6/LocoStor/internal/raid"
	"github.com/Phydran6/LocoStor/internal/smart"
	"github.com/Phydran6/LocoStor/internal/smb"
	"github.com/Phydran6/LocoStor/internal/sysinfo"
	"github.com/Phydran6/LocoStor/internal/system"
	"github.com/Phydran6/LocoStor/internal/tlsutil"
)

func TestChecks(t *testing.T) {
	temp := func(v int) *int { return &v }
	fs := func(used int64) []sysinfo.Filesystem {
		return []sysinfo.Filesystem{{Mount: "/x", Size: 100, Used: used}}
	}
	md := func(h string) []raid.Array { return []raid.Array{{Name: "md0", Health: h, Progress: -1}} }
	disk := func(h string, c *int) []smart.Disk {
		return []smart.Disk{{Device: "/dev/sda", Health: h, Temperature: c}}
	}
	cert := filepath.Join(t.TempDir(), "c.pem")
	if err := tlsutil.SelfSigned(cert, cert+".key", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	checked := system.Status{Available: true, CheckedAt: now}
	security, failed := checked, checked
	security.Security, security.Packages = 1, make([]system.Package, 2)
	failed.Error = "no network"

	for name, c := range map[string]struct {
		got  []Check
		want string
	}{
		"raid ok":         {RAID(md("ok"), nil), OK},
		"raid rebuilding": {RAID(md("rebuilding"), nil), Warning},
		"raid degraded":   {RAID(md("degraded"), nil), Critical},
		"raid failed":     {RAID(md("failed"), nil), Critical},
		"raid inactive":   {RAID(md("inactive"), nil), Warning},
		"raid none":       {RAID(nil, nil), Info},
		"raid error":      {RAID(nil, errors.New("x")), Unknown},

		"disk ok":           {Disks(disk("ok", temp(40)), nil, 55), OK},
		"disk hot":          {Disks(disk("ok", temp(55)), nil, 55), Warning},
		"disk hot, no max":  {Disks(disk("ok", temp(70)), nil, 0), OK},
		"disk failed + hot": {Disks(disk("failed", temp(70)), nil, 55), Critical},
		"disk asleep":       {Disks(disk("standby", nil), nil, 55), Info},
		"disk unknown":      {Disks(disk("unknown", nil), nil, 55), Unknown},

		"space ok":            {Space(fs(89), 90), OK},
		"space warning":       {Space(fs(90), 90), Warning},
		"space default limit": {Space(fs(90), 0), Warning},
		"space critical":      {Space(fs(98), 100), Critical},

		"memory ok":       {Memory(100, 50), OK},
		"memory low":      {Memory(100, 9), Warning},
		"memory critical": {Memory(100, 2), Critical},
		"memory unknown":  {Memory(0, 0), Unknown},

		"service runs":             {[]Check{Service(Shares, "smbd", "active", 2, "")}, OK},
		"service down with shares": {[]Check{Service(Shares, "smbd", "inactive", 2, "")}, Critical},
		"service not needed":       {[]Check{Service(Shares, "smbd", "inactive", 0, "")}, Info},
		"service crashed":          {[]Check{Service(Shares, "smbd", "failed", 0, "")}, Critical},
		"service unknown":          {[]Check{Service(Shares, "smbd", "unknown", 2, "")}, Unknown},

		"folders ok":  {Folders(Shares, "SMB folders", 1, nil, ""), OK},
		"folders bad": {Folders(Shares, "SMB folders", 1, []string{"x"}, ""), Warning},

		"users ok":       {[]Check{Users(Shares, []smb.User{{Name: "a", LinuxAccount: true}}, nil)}, OK},
		"users disabled": {[]Check{Users(Shares, []smb.User{{Name: "a", Disabled: true}}, nil)}, OK},
		"users broken":   {[]Check{Users(Shares, []smb.User{{Name: "a"}}, nil)}, Warning},

		"updates none":      {Updates(System, checked), OK},
		"updates security":  {Updates(System, security), Warning},
		"updates failed":    {Updates(System, failed), Unknown},
		"updates unchecked": {Updates(System, system.Status{Available: true}), Unknown},

		"cert ok":      {[]Check{Certificate(cert, now)}, OK},
		"cert ends":    {[]Check{Certificate(cert, now.AddDate(5, 0, -10))}, Warning},
		"cert expired": {[]Check{Certificate(cert, now.AddDate(6, 0, 0))}, Critical},
		"cert missing": {[]Check{Certificate(cert+".no", now)}, Unknown},
	} {
		if len(c.got) != 1 || c.got[0].Status != c.want {
			t.Errorf("%s: want %s, got %+v", name, c.want, c.got)
		}
	}

	checked.RebootRequired = true
	if got := Updates(System, checked); len(got) != 2 || got[1].Status != Warning {
		t.Errorf("restart not reported: %+v", got)
	}
}

func TestReportStatus(t *testing.T) {
	for _, c := range []struct {
		states []string
		want   string
	}{
		{nil, OK},
		{[]string{OK, Info, Unknown}, OK},
		{[]string{OK, Warning, Unknown}, Warning},
		{[]string{Warning, Critical, OK}, Critical},
	} {
		var checks []Check
		for _, s := range c.states {
			checks = append(checks, Check{Status: s})
		}
		if r := NewReport(time.Now(), checks); r.Status != c.want || r.Checks == nil {
			t.Errorf("%v: want %s, got %+v", c.states, c.want, r)
		}
	}
}

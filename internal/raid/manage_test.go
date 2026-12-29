package raid

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Phydran6/LocoStor/internal/tasks"
)

type fakeRun struct{ lsblk string }

func (f fakeRun) Run(_ context.Context, _, name string, args ...string) ([]byte, error) {
	if name == "lsblk" {
		return []byte(f.lsblk), nil
	}
	if name == "mdadm" && args[0] == "--detail" {
		return []byte("MD_LEVEL=raid1\nMD_UUID=11:22\n"), nil
	}
	return nil, nil
}

// raid6 with one slot rebuilding (sdi) and one empty, as in a real report.
const mdstat6 = `Personalities : [raid6]
md0 : active raid6 sdi[4] sde[3] sdh[2] sdf[1] sdb[0]
      7813529600 blocks super 1.2 level 6, 512k chunk, algorithm 2 [6/%s] [%s]
%s      bitmap: 2/15 pages [8KB], 65536KB chunk

unused devices: <none>
`

const lsblk6 = `{"blockdevices":[
 {"kname":"sda","type":"disk","size":"9000","fstype":null,"mountpoint":null,"children":[{"kname":"sda1","type":"part","size":99999999,"mountpoint":"/boot/efi"},{"kname":"sda3","type":"part","size":99999999,"fstype":"LVM2_member"}]},
 {"kname":"sdb","type":"disk","size":2000000,"serial":"B","rota":"1","fstype":"linux_raid_member","uuid":"ab-cd","children":[{"kname":"md0","type":"raid6","size":1,"fstype":"ext4","uuid":"FS","mountpoint":"/mnt/raid"}]},
 {"kname":"sdc","type":"disk","size":2000000,"serial":"C","rota":true},
 {"kname":"sdd","type":"disk","size":2000000,"serial":"D","rota":true,"children":[{"kname":"sdd1","type":"part","size":99999999,"fstype":"ntfs"}]},
 {"kname":"sdg","type":"disk","size":2000000,"serial":"G","rota":true,"fstype":"linux_raid_member","uuid":"ab-cd"},
 {"kname":"sdj","type":"disk","size":500,"serial":"J","rota":true},
 {"kname":"sdk","type":"disk","size":2000000,"serial":"K","fstype":"zfs_member"},
 {"kname":"sdl","type":"disk","size":2000000,"serial":"L"},
 {"kname":"sdi","type":"disk","size":2000000,"serial":"I","fstype":"linux_raid_member","uuid":"ab-cd"},
 {"kname":"zd0","type":"disk","size":2000000}
]}`

type env struct {
	*Manager
	t    *testing.T
	dir  string
	cmds []string
	fail map[string]int // command prefix -> failures left
}

func (e *env) put(name, v string) {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) mdstat(n, status, sync string) {
	r := strings.Replace(mdstat6, "%s", n, 1)
	r = strings.Replace(r, "%s", status, 1)
	e.put("proc/mdstat", strings.Replace(r, "%s", sync, 1))
}

func setup(t *testing.T) *env {
	e := &env{t: t, dir: t.TempDir(), fail: map[string]int{}}
	tm := tasks.New("", "test")
	tm.Exec = func(_ context.Context, _ []string, _ io.Writer, name string, args ...string) error {
		c := name + " " + strings.Join(args, " ")
		e.cmds = append(e.cmds, c)
		for p, n := range e.fail {
			if n > 0 && strings.HasPrefix(c, p) {
				e.fail[p]--
				return errors.New("busy")
			}
		}
		return nil
	}
	m := NewManager(fakeRun{lsblk6}, tm)
	m.ProcRoot, m.SysRoot, m.DevRoot = filepath.Join(e.dir, "proc"), filepath.Join(e.dir, "sys"), filepath.Join(e.dir, "dev")
	m.Conf, m.Fstab, m.QemuDir = filepath.Join(e.dir, "mdadm.conf"), filepath.Join(e.dir, "fstab"), filepath.Join(e.dir, "qemu")
	m.HasTool = func(n string) bool { return n == "mdadm" }
	m.retry = time.Millisecond
	e.Manager = m
	for _, d := range []string{"sdb", "sdf", "sdh", "sde", "sdi"} {
		e.put("dev/"+d, "")
	}
	e.put("qemu/100.conf", "scsi0: local:vm\nscsi1: /dev/sdl,size=1G\n")
	e.put("sys/block/md0/md/component_size", "1000")
	e.put("sys/block/md0/md/dev-sdi/slot", "4")
	e.put("sys/block/md0/md/dev-sdi/state", "spare")
	e.mdstat("4", "UUUU__", "      [>....]  recovery =  0.1% (1/2) finish=624.5min speed=52046K/sec\n")
	return e
}

func (e *env) id(name string) string {
	o, err := e.Overview(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	for _, d := range o.Disks {
		if d.Name == name {
			return d.ID
		}
	}
	e.t.Fatalf("no disk %s", name)
	return ""
}

func (e *env) do(r Request) (string, error) {
	e.t.Helper()
	e.cmds = nil
	t, err := e.Start(context.Background(), r)
	if err != nil {
		return "", err
	}
	for t.Info().Status == tasks.Running {
		time.Sleep(time.Millisecond)
	}
	if t.Info().Status != tasks.OK {
		err = errors.New(t.Info().Error)
	}
	return strings.Join(e.cmds, "\n"), err
}

func (e *env) refused(r Request, want string) {
	e.t.Helper()
	out, err := e.do(r)
	if err == nil || !strings.Contains(err.Error(), want) || out != "" {
		e.t.Errorf("%+v: got %q, %v; want error %q", r, out, err, want)
	}
}

func (e *env) runs(r Request, want string) {
	e.t.Helper()
	out, err := e.do(r)
	if err != nil || out != want {
		e.t.Errorf("%+v: %v\ngot:\n%s\nwant:\n%s", r, err, out, want)
	}
}

func TestOverview(t *testing.T) {
	e := setup(t)
	o, err := e.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := o.Arrays[0]
	if a.Redundancy != 0 || !a.Bitmap || a.FSType != "ext4" || a.InUse != "mounted at /mnt/raid" || a.Health != "rebuilding" {
		t.Errorf("array: %+v", a)
	}
	if m := a.Members[4]; m.Name != "sdi" || m.State != "rebuilding" || m.Slot != 4 {
		t.Errorf("rebuilding member: %+v", m)
	}
	free := ""
	for _, d := range o.Disks {
		if d.Free {
			free += d.Name + " "
		}
		if d.Name == "zd0" {
			t.Error("zvol listed as disk")
		}
	}
	if free != "sdc sdd sdd1 sdg sdj " {
		t.Errorf("free disks: %s", free)
	}
}

func TestAddAndRemove(t *testing.T) {
	e := setup(t)
	e.runs(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdc")}}, "mdadm --manage /dev/md0 --add /dev/sdc")
	e.refused(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdd")}}, "not empty")
	e.runs(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdd")}, Erase: true},
		"wipefs -a /dev/sdd1\nwipefs -a /dev/sdd\nmdadm --manage /dev/md0 --add /dev/sdd")
	e.refused(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdd"), e.id("sdd1")}, Erase: true}, "only one")
	e.refused(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdj")}}, "too small")
	for name, why := range map[string]string{"sda": "mounted", "sda3": "LVM", "sdb": "member", "sdk": "ZFS", "sdl": "VM 100"} {
		e.refused(Request{Action: "add", Array: "md0", Disks: []string{e.id(name)}, Erase: true}, why)
	}
	e.refused(Request{Action: "add", Array: "md0", Disks: []string{"sdc|other|1||"}}, "has changed")

	// A former member continues with the bitmap, or is rebuilt.
	e.runs(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdg")}}, "mdadm --manage /dev/md0 --re-add /dev/sdg")
	e.fail["mdadm --manage /dev/md0 --re-add"] = 1
	e.runs(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdg")}},
		"mdadm --manage /dev/md0 --re-add /dev/sdg\nwipefs -a /dev/sdg\nmdadm --manage /dev/md0 --add /dev/sdg")

	// Two of six disks are missing: nothing active may be removed.
	e.refused(Request{Action: "remove", Array: "md0", Member: "sdb"}, "no redundancy left")
	e.fail["mdadm --manage /dev/md0 --remove"] = 1
	rm := "mdadm --manage /dev/md0 --remove /dev/sdi"
	e.runs(Request{Action: "remove", Array: "md0", Member: "sdi"}, "mdadm --manage /dev/md0 --fail /dev/sdi\n"+rm+"\n"+rm)
	e.refused(Request{Action: "remove", Array: "md0", Member: "sdc"}, "not found")
	e.refused(Request{Action: "remove", Array: "md9", Member: "sdc"}, "not found")

	// A failed array may still be saved, so no disk is written.
	e.mdstat("3", "UUU___", "")
	e.refused(Request{Action: "add", Array: "md0", Disks: []string{e.id("sdg")}, Erase: true}, "has failed")
}

func TestReplaceGrowCheck(t *testing.T) {
	e := setup(t)
	busy := []Request{
		{Action: "replace", Array: "md0", Member: "sdb", Disks: []string{e.id("sdc")}},
		{Action: "check", Array: "md0"}, {Action: "grow-size", Array: "md0"},
	}
	for _, r := range busy {
		e.refused(r, "complete and idle")
	}
	e.refused(Request{Action: "idle", Array: "md0"}, "no check")
	e.mdstat("6", "UUUUUU", "")
	e.runs(busy[0], "mdadm --manage /dev/md0 --add /dev/sdc\nmdadm --manage /dev/md0 --replace /dev/sdb --with /dev/sdc")
	e.runs(busy[1], "mdadm --action=check /dev/md0")
	e.runs(busy[2], "mdadm --grow /dev/md0 --size=max")
	e.runs(Request{Action: "resize-fs", Array: "md0"}, "resize2fs /dev/md0")
	e.refused(Request{Action: "grow", Array: "md0", RaidDevices: 7}, "spare disks are needed")
	e.refused(Request{Action: "grow", Array: "md0", RaidDevices: 5}, "cannot be reduced")
	e.refused(Request{Action: "stop", Array: "md0"}, "mounted")
	e.refused(Request{Action: "delete", Array: "md0", Confirm: "md0"}, "mounted")
	e.refused(Request{Action: "speed", Array: "md0", SpeedMin: 9, SpeedMax: 5}, "higher")
	if _, err := e.do(Request{Action: "speed", Array: "md0", SpeedMin: 90000}); err != nil || e.sysInt("md0", "sync_speed_min") != 90000 {
		t.Errorf("speed not set: %v", err)
	}
}

func TestCreateAndDelete(t *testing.T) {
	e := setup(t)
	e.put("mdadm.conf", "MAILADDR root\n")
	r := Request{Action: "create", Level: "raid1", Disks: []string{e.id("sdc"), e.id("sdd")}}
	e.refused(r, "not empty")
	r.Erase = true
	e.runs(r, "wipefs -a /dev/sdd1\nwipefs -a /dev/sdd\nmdadm --create /dev/md1 --run --metadata=1.2 --level=1 --raid-devices=2 --bitmap=internal /dev/sdc /dev/sdd")
	if b, _ := os.ReadFile(e.Conf); string(b) != "MAILADDR root\nARRAY /dev/md1 metadata=1.2 UUID=11:22\n" {
		t.Errorf("conf:\n%s", b)
	}
	e.refused(Request{Action: "create", Level: "raid6", Disks: r.Disks, Erase: true}, "at least 4")
	// The former member of a running array needs the confirmation here.
	e.refused(Request{Action: "create", Level: "raid1", Disks: []string{e.id("sdc"), e.id("sdg")}}, "not empty")

	e.put("mdadm.conf", "ARRAY /dev/md0 num-devices=6\n   UUID=ab:cd\nMAILADDR root\n")
	e.run = fakeRun{strings.Replace(lsblk6, `"mountpoint":"/mnt/raid"`, `"mountpoint":null`, 1)}
	e.put("fstab", "UUID=FS /mnt/raid ext4 defaults 0 2\n")
	e.refused(Request{Action: "delete", Array: "md0"}, "type md0")
	out, err := e.do(Request{Action: "delete", Array: "md0", Confirm: "md0"})
	if err != nil || !strings.HasPrefix(out, "mdadm --stop /dev/md0\nmdadm --zero-superblock /dev/sdb") {
		t.Errorf("delete: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(e.Conf); strings.Contains(string(b), "ab:cd") || !strings.Contains(string(b), "MAILADDR") {
		t.Errorf("conf:\n%s", b)
	}
	// If the array cannot be stopped its disks stay untouched.
	e.fail["mdadm --stop"] = 1
	if out, err := e.do(Request{Action: "delete", Array: "md0", Confirm: "md0"}); err == nil || out != "mdadm --stop /dev/md0" {
		t.Errorf("delete after failed stop: %v\n%s", err, out)
	}
}

func TestEditConf(t *testing.T) {
	in := "ARRAY /dev/md0 level=raid6 num-devices=6\n   UUID=aa:bb spares=1\nARRAY /dev/md1 UUID=cc:dd num-devices=2\n"
	if got := editConf(in, "aabb", "", true); got != "ARRAY /dev/md1 UUID=cc:dd num-devices=2\n" {
		t.Errorf("drop: %q", got)
	}
	if got := editConf(in, "aabb", "", false); got != "ARRAY /dev/md0 level=raid6\n   UUID=aa:bb\nARRAY /dev/md1 UUID=cc:dd num-devices=2\n" {
		t.Errorf("counts: %q", got)
	}
}

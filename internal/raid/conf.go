package raid

import (
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/Phydran6/LocoStor/internal/fsutil"
)

var (
	confUUIDRe = regexp.MustCompile(`(?i)\buuid=([0-9a-f:]+)`)
	// These must match on assembly, so an old value keeps a grown array
	// from starting at boot.
	confCountRe = regexp.MustCompile(`(?i)\s+(num-devices|spares)=\d+`)
)

// editConf returns mdadm.conf with the ARRAY line of uuid removed (drop),
// or without its fixed disk counts. line is appended if uuid has no entry.
func editConf(conf, uuid, line string, drop bool) string {
	var out []string
	found := false
	lines := strings.Split(strings.TrimRight(conf, "\n"), "\n")
	for i := 0; i < len(lines); {
		// Indented lines continue the entry before them.
		j := i + 1
		for j < len(lines) && lines[j] != "" && (lines[j][0] == ' ' || lines[j][0] == '\t') {
			j++
		}
		entry := strings.Join(lines[i:j], "\n")
		i = j
		g := confUUIDRe.FindStringSubmatch(entry)
		if strings.HasPrefix(strings.ToUpper(entry), "ARRAY") && g != nil && hexOnly(g[1]) == hexOnly(uuid) {
			found = true
			if drop {
				continue
			}
			entry = confCountRe.ReplaceAllString(entry, "")
		}
		out = append(out, entry)
	}
	if !found && !drop && line != "" {
		out = append(out, line)
	}
	return strings.TrimLeft(strings.Join(out, "\n")+"\n", "\n")
}

// updateConf edits the file and reports whether it changed.
func (m *Manager) updateConf(uuid, line string, drop bool) (bool, error) {
	if uuid == "" {
		return false, nil
	}
	old, err := os.ReadFile(m.Conf)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	next := editConf(string(old), uuid, line, drop)
	if next == string(old) || (len(old) == 0 && strings.TrimSpace(next) == "") {
		return false, nil
	}
	if len(old) > 0 {
		if err := fsutil.Backup(m.Conf, old, 0o644, 5); err != nil {
			return false, err
		}
	}
	return true, fsutil.WriteFileAtomic(m.Conf, []byte(next), 0o644)
}

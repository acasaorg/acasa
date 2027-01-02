package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"time"

	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/release"
)

var releaseVersionRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([.+-][0-9A-Za-z.+-]*)?$`)

func isValidUpdateStep(step release.Step) bool {
	switch step {
	case release.Asked, release.Copy, release.Switch, release.Undo, release.Undone, release.Keep:
		return true
	default:
		return false
	}
}

func checkUpdates(cfg Config) Check {
	check := lastUpdate(cfg)
	folder := cfg.ListsDir
	if folder == "" {
		folder = lists.Folder
	}
	if now := time.Now(); check.Status == StatusOK && lists.Stuck(folder, filepath.Join(cfg.DataDir, "hostd"), now) {
		return result("updates", StatusWarn, "lists_stuck",
			"acasa has asked for a new look at GitHub, and nothing has run. See systemctl status acasa-lists.path acasa-lists.service", check.Details)
	}
	if silent := lists.Silent(folder); check.Status == StatusOK && silent >= lists.Oldest { // only root can see it
		return result("updates", StatusWarn, "list_old",
			fmt.Sprintf("GitHub hasn't sent a list of versions for %d days, so acasa installs and updates nothing. Check the internet connection and the clock, and see journalctl -u acasa-lists", int(silent.Hours()/24)),
			check.Details)
	}
	return check
}

func lastUpdate(cfg Config) Check {
	updaterDir := filepath.Join(cfg.DataDir, "updater")
	journalPath := filepath.Join(updaterDir, "journal.json")

	raw, err := readRegularBounded(journalPath)
	switch {
	case err == nil:
		var j release.Journal
		if uErr := json.Unmarshal(raw, &j); uErr != nil ||
			!releaseVersionRe.MatchString(j.From) || !releaseVersionRe.MatchString(j.To) || (j.From == j.To) != (j.Restore != nil) ||
			!isValidUpdateStep(j.Step) {
			return result("updates", StatusFail, "journal_damaged",
				"update journal is damaged; inspect journalctl -u acasa-update -u acasa-recover before starting another update",
				map[string]string{"open_update": "true", "reason": "journal_damaged"})
		}
		details := map[string]string{
			"open_update": "true",
			"step":        string(j.Step),
			"from":        j.From,
			"to":          j.To,
		}
		if j.Restore != nil {
			return result("updates", StatusWarn, "update_open",
				fmt.Sprintf("a restore is open at step %s; wait for it to finish or inspect journalctl -u acasa-update -u acasa-recover", j.Step), details)
		}
		return result("updates", StatusWarn, "update_open",
			fmt.Sprintf("an update from %s to %s is open at step %s; wait for it to finish or inspect journalctl -u acasa-update -u acasa-recover", j.From, j.To, j.Step),
			details)
	case isPermErr(err):
		return result("updates", StatusUnknown, "permission_denied",
			"not enough rights to inspect the updater folder",
			map[string]string{"reason": "permission_denied"})
	case !errors.Is(err, fs.ErrNotExist):
		return result("updates", StatusFail, "journal_damaged",
			"update journal is not a readable regular file; inspect journalctl -u acasa-update -u acasa-recover",
			map[string]string{"open_update": "true", "reason": "invalid_file"})
	}

	resultPath := filepath.Join(updaterDir, "result.json")
	raw, err = readRegularBounded(resultPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return result("updates", StatusOK, "none", "no self-update recorded yet",
			map[string]string{"open_update": "false"})
	case isPermErr(err):
		return result("updates", StatusUnknown, "permission_denied",
			"not enough rights to inspect the last update result",
			map[string]string{"reason": "permission_denied"})
	case err != nil:
		return result("updates", StatusWarn, "result_damaged",
			"last update result is not a readable regular file; inspect journalctl -u acasa-update -u acasa-recover",
			map[string]string{"open_update": "false", "reason": "invalid_file"})
	}

	var r release.Result
	if err := json.Unmarshal(raw, &r); err != nil || !releaseVersionRe.MatchString(r.From) || !releaseVersionRe.MatchString(r.To) {
		return result("updates", StatusWarn, "result_damaged",
			"last update result is damaged; inspect journalctl -u acasa-update -u acasa-recover",
			map[string]string{"open_update": "false", "reason": "invalid_json"})
	}
	details := map[string]string{
		"open_update": "false",
		"last_worked": fmt.Sprintf("%t", r.Worked),
		"from":        r.From,
		"to":          r.To,
	}
	if r.Restored && !r.Worked {
		return result("updates", StatusWarn, "last_update_failed",
			"the last restore failed, and the data from before is back; inspect journalctl -u acasa-update -u acasa-recover", details)
	}
	if r.Restored {
		return result("updates", StatusOK, "ok", "the last restore succeeded", details)
	}
	if !r.Worked {
		return result("updates", StatusWarn, "last_update_failed",
			fmt.Sprintf("last update from %s to %s failed and rolled back; inspect journalctl -u acasa-update -u acasa-recover", r.From, r.To),
			details)
	}
	return result("updates", StatusOK, "ok",
		fmt.Sprintf("last update from %s to %s succeeded", r.From, r.To),
		details)
}

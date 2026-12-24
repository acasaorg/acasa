package docs_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const maxHeldBackAgeDays = 60

// checkHeldBack parses every Markdown table in content that has a "Last reviewed"
// column and ensures each row carries a valid YYYY-MM-DD date within maxDays of now.
func checkHeldBack(content string, now time.Time, maxDays int) error {
	lines := strings.Split(content, "\n")
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	var (
		errs         []string
		reviewCol    = -1
		inTable      bool
		checkedRows  int
		expectBanner bool
	)

	for i, raw := range lines {
		lineNum := i + 1
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
			inTable = false
			reviewCol = -1
			expectBanner = false
			continue
		}

		cells := splitMarkdownRow(line)
		if !inTable {
			inTable = true
			reviewCol = -1
			for idx, c := range cells {
				if strings.EqualFold(c, "Last reviewed") {
					reviewCol = idx
					break
				}
			}
			expectBanner = reviewCol >= 0
			continue
		}

		if reviewCol < 0 {
			continue
		}
		if expectBanner {
			expectBanner = false
			if isSeparatorRow(cells) {
				continue
			}
		}

		checkedRows++
		if reviewCol >= len(cells) {
			errs = append(errs, fmt.Sprintf("line %d: missing Last reviewed column", lineNum))
			continue
		}
		dateText := cells[reviewCol]
		reviewed, err := time.Parse("2006-01-02", dateText)
		if err != nil {
			errs = append(errs, fmt.Sprintf("line %d: invalid Last reviewed date %q (want YYYY-MM-DD)", lineNum, dateText))
			continue
		}
		ageDays := int(today.Sub(reviewed).Hours() / 24)
		// Allow 1 day of timezone slack (e.g. UTC+2/UTC+14 vs UTC CI runner).
		if ageDays < -1 {
			errs = append(errs, fmt.Sprintf("line %d: Last reviewed date %s is in the future", lineNum, dateText))
			continue
		}
		if ageDays > maxDays {
			item := ""
			if len(cells) > 0 {
				item = cells[0]
			}
			errs = append(errs, fmt.Sprintf("line %d (%s): last reviewed %s (%d days ago, limit is %d days)", lineNum, item, dateText, ageDays, maxDays))
		}
	}

	if checkedRows == 0 {
		errs = append(errs, "no table rows with a 'Last reviewed' column found")
	}
	if len(errs) > 0 {
		return fmt.Errorf("held-back.md review check failed:\n- %s", strings.Join(errs, "\n- "))
	}
	return nil
}

func splitMarkdownRow(line string) []string {
	trimmed := strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isSeparatorRow(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.Trim(c, ":- ")
		if c != "" {
			return false
		}
	}
	return true
}

func TestHeldBackIsCurrent(t *testing.T) {
	data, err := os.ReadFile("held-back.md")
	if err != nil {
		t.Fatalf("read held-back.md: %v", err)
	}
	if err := checkHeldBack(string(data), time.Now().UTC(), maxHeldBackAgeDays); err != nil {
		t.Fatal(err)
	}
}

func TestCheckHeldBack(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "fresh entries pass",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| foo | bar | baz | 2026-12-23 |
| qux | old | fix | 2026-10-25 |
`,
		},
		{
			name: "entry older than 60 days fails",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| stale-pkg | waiting | fixed | 2026-10-24 |
`,
			wantErr: "61 days ago, limit is 60 days",
		},
		{
			name: "future date fails",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| future-pkg | waiting | fixed | 2026-12-26 |
`,
			wantErr: "in the future",
		},
		{
			name: "malformed date fails",
			content: `
| What | Last reviewed |
| --- | --- |
| bad-pkg | Dec 2026 |
`,
			wantErr: "invalid Last reviewed date",
		},
		{
			name: "no review table fails",
			content: `
| What | Note |
| --- | --- |
| foo | bar |
`,
			wantErr: "no table rows",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkHeldBack(tc.content, now, maxHeldBackAgeDays)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

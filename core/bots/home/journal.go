package home

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

var rePRNumber = regexp.MustCompile(`#(\d+)$`)

// JournalEntry describes a closed work item to append deterministically to memory/journal/YYYY-MM.md.
type JournalEntry struct {
	Number    int
	Title     string
	Status    string
	PRRefs    []string
	ClosedAt  time.Time
	ClosedFor string
}

// FormatJournalLines builds canonical "- YYYY-MM-DD | item #N | ..." lines for an item.
func FormatJournalLines(entry JournalEntry) []string {
	date := entry.ClosedAt.UTC().Format("2006-01-02")
	title := cleanJournalField(entry.Title)
	head := fmt.Sprintf("- %s | item #%d", date, entry.Number)
	tail := ""
	if cf := cleanJournalField(entry.ClosedFor); cf != "" {
		tail = " | " + cf
	}

	seen := make(map[string]struct{}, len(entry.PRRefs))
	prs := make([]string, 0, len(entry.PRRefs))
	for _, ref := range entry.PRRefs {
		cleanRef := strings.TrimPrefix(strings.TrimSpace(ref), "pr:")
		if cleanRef == "" {
			continue
		}
		if _, dup := seen[cleanRef]; dup {
			continue
		}
		seen[cleanRef] = struct{}{}
		prs = append(prs, cleanRef)
	}
	if len(prs) == 0 {
		return []string{fmt.Sprintf("%s | %s | %s%s", head, entry.Status, title, tail)}
	}

	numCounts := make(map[string]int, len(prs))
	for _, ref := range prs {
		if m := rePRNumber.FindStringSubmatch(ref); len(m) == 2 {
			numCounts[m[1]]++
		}
	}
	out := make([]string, 0, len(prs))
	for _, ref := range prs {
		label := "PR " + ref
		if m := rePRNumber.FindStringSubmatch(ref); len(m) == 2 && numCounts[m[1]] == 1 {
			label = "PR #" + m[1]
		}
		out = append(out, fmt.Sprintf("%s | %s | %s | %s%s", head, entry.Status, label, title, tail))
	}
	return out
}

// AppendMonthlyJournal deterministically and idempotently appends closed item
// lines to <folder>/memory/journal/YYYY-MM.md without invoking any LLM.
func AppendMonthlyJournal(folder string, entries []JournalEntry) (int, error) {
	unlock := pathguard.LockPath(folder)
	defer unlock()

	byMonth := make(map[string][]string)
	for _, entry := range entries {
		month := entry.ClosedAt.UTC().Format("2006-01")
		byMonth[month] = append(byMonth[month], FormatJournalLines(entry)...)
	}
	months := make([]string, 0, len(byMonth))
	for m := range byMonth {
		months = append(months, m)
	}
	sort.Strings(months)

	journalDir := filepath.Join(folder, "memory", "journal")
	if err := os.MkdirAll(journalDir, 0o700); err != nil {
		return 0, err
	}

	added := 0
	for _, month := range months {
		path := filepath.Join(journalDir, month+".md")
		existingRaw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return added, err
		}
		existingText := string(existingRaw)
		haveKeys := make(map[string]struct{})
		for _, line := range splitNormalizedLines(existingText) {
			if k := journalCloseKey(line); k != "" {
				haveKeys[k] = struct{}{}
			}
		}

		var fresh []string
		seenBatch := make(map[string]struct{})
		for _, line := range byMonth[month] {
			if _, dupLine := seenBatch[line]; dupLine {
				continue
			}
			k := journalCloseKey(line)
			if _, already := haveKeys[k]; already {
				continue
			}
			seenBatch[line] = struct{}{}
			fresh = append(fresh, line)
		}
		if len(fresh) == 0 {
			continue
		}

		var next string
		if errors.Is(err, os.ErrNotExist) || strings.TrimSpace(existingText) == "" {
			next = "# Journal " + month + "\n" + strings.Join(fresh, "\n") + "\n"
		} else {
			next = strings.TrimRight(existingText, "\r\n") + "\n" + strings.Join(fresh, "\n") + "\n"
		}
		if err := pathguard.WriteFileAtomic(path, []byte(next), 0o600); err != nil {
			return added, err
		}
		added += len(fresh)
	}
	return added, nil
}

func journalCloseKey(line string) string {
	parts := strings.SplitN(line, " | ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "- ") {
		return ""
	}
	return parts[0] + " | " + parts[1]
}

func cleanJournalField(s string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(s), "|", "/")
	return reMultiSpace.ReplaceAllString(cleaned, " ")
}

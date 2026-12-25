package storage

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const dateLayout = "2006-01-02"

// DatePrefix returns the filename prefix for a given run date, e.g.
// "2026-12-25-" (no prefix) or "mtc-2026-12-25-" (with filenamePrefix="mtc").
func DatePrefix(filenamePrefix string, runTime time.Time) string {
	datePart := runTime.Format(dateLayout)
	if filenamePrefix != "" {
		return filenamePrefix + "-" + datePart + "-"
	}
	return datePart + "-"
}

// FormatBackupFilename builds the final filename using YYYY-MM-DD-urutan
// (optionally prefixed with filenamePrefix), e.g. "2026-12-25-001.sql.gz".
func FormatBackupFilename(filenamePrefix string, runTime time.Time, seq, seqDigits int, ext string) string {
	if seqDigits < 1 {
		seqDigits = 3
	}
	return fmt.Sprintf("%s%0*d%s", DatePrefix(filenamePrefix, runTime), seqDigits, seq, ext)
}

// NextSequence inspects existing remote files for the same day and returns max(seq)+1.
// Because sequence numbers are derived directly from the remote folder/prefix, the tool
// stays completely stateless across server reinstalls or container recreations.
func NextSequence(filenamePrefix string, runTime time.Time, existing []RemoteFile) int {
	prefix := DatePrefix(filenamePrefix, runTime)
	maxSeq := 0

	for _, f := range existing {
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(f.Name, prefix)
		// Sequence digits precede the first extension dot (e.g. "001.sql.gz" -> "001").
		seqPart := rest
		if dot := strings.IndexByte(rest, '.'); dot >= 0 {
			seqPart = rest[:dot]
		}
		if seqPart == "" {
			continue
		}
		n, err := strconv.Atoi(seqPart)
		if err != nil || n <= 0 {
			continue
		}
		if n > maxSeq {
			maxSeq = n
		}
	}

	return maxSeq + 1
}

var backupDatePattern = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-(\d+)(?:\..+)?$`)

// ParseBackupDate extracts the YYYY-MM-DD date from a backup filename managed by this tool.
// Returns (zero, false) for unrelated files so retention never touches non-backup files.
func ParseBackupDate(filenamePrefix, name string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	trimmed := name
	if filenamePrefix != "" {
		wantPrefix := filenamePrefix + "-"
		if !strings.HasPrefix(trimmed, wantPrefix) {
			return time.Time{}, false
		}
		trimmed = strings.TrimPrefix(trimmed, wantPrefix)
	}
	matches := backupDatePattern.FindStringSubmatch(trimmed)
	if len(matches) < 2 {
		return time.Time{}, false
	}
	parsed, err := time.ParseInLocation(dateLayout, matches[1], loc)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

// ExpiredFiles returns backups whose filename date is strictly older than the retention cutoff,
// excluding excludeID (the newly uploaded backup) so a run can never prune itself.
func ExpiredFiles(filenamePrefix string, files []RemoteFile, now time.Time, retentionDays int, excludeID string) []RemoteFile {
	return ExpiredFilesWithMinKeep(filenamePrefix, files, now, retentionDays, excludeID, 0)
}

// ExpiredFilesWithMinKeep returns expired managed backups while guaranteeing that at least
// minKeep newest backups (including excludeID) are retained, protecting against total wipeout
// if the server clock jumps forward or backups were interrupted for several days.
func ExpiredFilesWithMinKeep(filenamePrefix string, files []RemoteFile, now time.Time, retentionDays int, excludeID string, minKeep int) []RemoteFile {
	if retentionDays <= 0 {
		return nil
	}
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	cutoff := today.AddDate(0, 0, -retentionDays)

	type managedFile struct {
		file RemoteFile
		date time.Time
	}

	var managed []managedFile
	excludeSeen := false
	for _, f := range files {
		if excludeID != "" && f.ID == excludeID {
			excludeSeen = true
		}
		fileDate, ok := ParseBackupDate(filenamePrefix, f.Name, loc)
		if !ok {
			continue
		}
		managed = append(managed, managedFile{file: f, date: fileDate})
	}

	protected := make(map[string]struct{})
	if excludeID != "" {
		protected[excludeID] = struct{}{}
	}

	if minKeep > 0 {
		sort.SliceStable(managed, func(i, j int) bool {
			if !managed[i].date.Equal(managed[j].date) {
				return managed[i].date.After(managed[j].date)
			}
			return managed[i].file.Name > managed[j].file.Name
		})

		kept := 0
		if excludeID != "" && !excludeSeen {
			// Freshly uploaded backup is not in the listed slice yet, so it already fills 1 keep slot.
			kept = 1
		}
		for _, m := range managed {
			if kept >= minKeep {
				break
			}
			protected[m.file.ID] = struct{}{}
			kept++
		}
	}

	var expired []RemoteFile
	for _, f := range files {
		if _, ok := protected[f.ID]; ok {
			continue
		}
		fileDate, ok := ParseBackupDate(filenamePrefix, f.Name, loc)
		if !ok {
			continue
		}
		if fileDate.Before(cutoff) {
			expired = append(expired, f)
		}
	}
	return expired
}

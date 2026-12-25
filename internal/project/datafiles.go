package project

import (
	"maps"
	"os"
)

// datafiles.go notices changes of files that no editor reports, such as the JSON files
// that a diagnostic follows from.

// FileStamp returns what changes when the file at path does. It is "" for a file so new
// that a later write may leave it the same stamp.
func FileStamp(path string) string {
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return "none"
	case isRacy(info):
		return ""
	}
	return stampText(info)
}

// TrackFiles remembers the files whose content the diagnostics of source follow from, in
// place of any earlier ones. stamps has the FileStamp of each path from before it was read.
// When one changes, a Change lists source as affected.
func (k *Keeper) TrackFiles(source string, stamps map[string]string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(stamps) == 0 {
		delete(k.files, source)
	} else {
		k.files[source] = stamps
	}
}

// CheckFiles looks for changes of the tracked files. Poll does this too.
func (k *Keeper) CheckFiles() {
	k.mu.Lock()
	maps.DeleteFunc(k.files, func(source string, _ map[string]string) bool {
		return k.state != nil && !k.open[source] && !k.state.hasFile(source)
	})
	files := maps.Clone(k.files)
	k.mu.Unlock()

	now := map[string]string{}
	var touched []string
	for source, stamps := range files {
		for path, stamp := range stamps {
			if _, known := now[path]; !known {
				now[path] = FileStamp(path)
			}
			if stamp == "" || stamp != now[path] {
				touched = append(touched, source)
				break
			}
		}
	}
	if len(touched) > 0 {
		k.Touch(touched...)
	}
}

package desktop

import "github.com/asam-masa/manga-update-manager/internal/platform"

type BackupLocation struct {
	Kind string
	Path string
}

type BackupLocations struct {
	Publication   string
	ConfirmedPath string
	Candidates    []BackupLocation
}

// PresentBackupLocations describes paths observed during a backup.
func PresentBackupLocations(destination string, publication platform.BackupPublication,
	cleanupTemporary string, temporaryAbsent bool, additional []BackupLocation,
) BackupLocations {
	out := BackupLocations{Publication: "unknown", Candidates: []BackupLocation{}}
	add := func(kind, path string) {
		if path == "" {
			return
		}
		item := BackupLocation{Kind: kind, Path: path}
		for _, existing := range out.Candidates {
			if existing == item {
				return
			}
		}
		out.Candidates = append(out.Candidates, item)
	}
	p := publication
	switch p.State {
	case platform.BackupPublishConfirmed:
		out.Publication = "confirmed"
	case platform.BackupPublishCollision:
		out.Publication = "collision"
	case platform.BackupPublishNotAttempted:
		out.Publication = "not_attempted"
	}
	if p.State == platform.BackupPublishConfirmed {
		out.ConfirmedPath = p.FinalPath
	} else {
		if !temporaryAbsent {
			add("temporary_zip", p.TemporaryPath)
			add("temporary_zip", cleanupTemporary)
		}
		if p.State != platform.BackupPublishNotAttempted && p.State != platform.BackupPublishCollision {
			add("publication_target", destination)
			add("publication_target", p.FinalPath)
		}
	}
	for _, item := range additional {
		add(item.Kind, item.Path)
	}
	return out
}

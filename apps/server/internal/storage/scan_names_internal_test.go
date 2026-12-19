package storage

import "testing"

func TestScannerNameBeforeAndAfterVerification(t *testing.T) {
	for _, tc := range []struct{ file, title, date, resolution string }{
		{"folder/Night_Walk_8K_180x180_3dh.mp4", "Night Walk", "", "8K"},
		{"a-walk-at-dawn-7K_180_LR.mp4", "a walk at dawn", "", "7K"},
		{"Northern_Sky_18901_LR_180.mp4", "Northern Sky", "", ""},
		{"123-2026.04.01-Day at the Lake.mp4", "Day at the Lake", "2026-04-01", ""},
		{"Studio - 2026-06-03 - Mountain Walk - [WEBDL-2160p]-XTR.mp4", "Mountain Walk", "2026-06-03", "2160p"},
		{"The.Lattice.1999.2160p.UHD.BluRay.mkv", "The Lattice", "", "2160p"},
		{"180 Degrees.mp4", "180 Degrees", "", ""},
		{"Spider-Man.mp4", "Spider-Man", "", ""},
	} {
		t.Run(tc.file, func(t *testing.T) {
			hint := scannerName(tc.file, InspectionResult{})
			if hint.Title != tc.title || hint.Date != tc.date || hint.Technical.Resolution != tc.resolution {
				t.Fatalf("title=%q date=%q resolution=%q", hint.Title, hint.Date, hint.Technical.Resolution)
			}
			if got := scannerTitle(tc.file, InspectionResult{Width: 7680, Height: 3840, DurationMS: 600000}); got != hint.Title {
				t.Fatalf("title changed to %q", got)
			}
		})
	}
}

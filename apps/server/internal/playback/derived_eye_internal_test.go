package playback

import (
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A derived 2D picture of a packed stereo frame
// keeps the eye asked for, read from the stored eye regions, so a
// right-eye-first file shows its left eye, as its seek video does.
func TestDerived2DKeepsTheRequestedEyeAndAgreesWithTheSeekVideo(t *testing.T) {
	seekVideoRegion := map[string]transcode.EyeRegion{
		storage.SeekVideoEyeLeftHalf:   {U: 0, V: 0, Width: .5, Height: 1},
		storage.SeekVideoEyeRightHalf:  {U: .5, V: 0, Width: .5, Height: 1},
		storage.SeekVideoEyeTopHalf:    {U: 0, V: 0, Width: 1, Height: .5},
		storage.SeekVideoEyeBottomHalf: {U: 0, V: .5, Width: 1, Height: .5},
	}
	for _, test := range []struct {
		layout, order string
		left, right   transcode.EyeRegion
	}{
		{"side_by_side", "left_first", transcode.EyeRegion{Width: .5, Height: 1}, transcode.EyeRegion{U: .5, Width: .5, Height: 1}},
		{"side_by_side", "right_first", transcode.EyeRegion{U: .5, Width: .5, Height: 1}, transcode.EyeRegion{Width: .5, Height: 1}},
		{"top_bottom", "left_first", transcode.EyeRegion{Width: 1, Height: .5}, transcode.EyeRegion{V: .5, Width: 1, Height: .5}},
		{"top_bottom", "right_first", transcode.EyeRegion{V: .5, Width: 1, Height: .5}, transcode.EyeRegion{Width: 1, Height: .5}},
	} {
		presentation := storage.Presentation{Projection: "rectilinear", StereoLayout: test.layout, EyeOrder: test.order}
		for requested, want := range map[FlatEyeMode]transcode.EyeRegion{FlatEyeLeft: test.left, FlatEyeAuto: test.left,
			FlatEyeRight: test.right} {
			got := derivedEyeRegion(presentation, requested)
			if got == nil || *got != want {
				t.Fatalf("%s %s %s: eye region = %+v, want %+v", test.layout, test.order, requested, got, want)
			}
		}
		// The seek video keeps the viewer's left eye; the default derived picture is the same eye.
		if seek := seekVideoRegion[storage.SeekVideoEye(test.layout, test.order)]; seek != test.left {
			t.Fatalf("%s %s: seek video keeps %+v, playback %+v", test.layout, test.order, seek, test.left)
		}
	}
	if derivedEyeRegion(storage.Presentation{Projection: "rectilinear", StereoLayout: "mono"}, FlatEyeLeft) != nil {
		t.Fatal("a mono frame was cropped")
	}
}

func TestDerived2DFilterCropsTheChosenEye(t *testing.T) {
	derived2DFilter := func(session storage.PlaybackSession, eye *transcode.EyeRegion) (string, error) {
		view, err := derived2DView(session, transcode.Plan{EyeRegion: eye})
		if err != nil {
			return "", err
		}
		return view.CPUFilter()
	}
	filter, err := derived2DFilter(storage.PlaybackSession{Projection: "rectilinear", StereoLayout: "side_by_side"},
		&transcode.EyeRegion{U: .5, Width: .5, Height: 1})
	if err != nil || !strings.HasPrefix(filter, "crop=trunc(iw*0.500000/2)*2:trunc(ih*1.000000/2)*2:trunc(iw*0.500000/2)*2:") {
		t.Fatalf("right-half crop = %q, %v", filter, err)
	}
	legacy, err := derived2DFilter(storage.PlaybackSession{Projection: "rectilinear", StereoLayout: "top_bottom"}, nil)
	if err != nil || legacy != "crop=iw:ih/2:0:0" {
		t.Fatalf("plan without an eye region = %q, %v", legacy, err)
	}
	if _, err := derived2DFilter(storage.PlaybackSession{Projection: "rectilinear", StereoLayout: "side_by_side"},
		&transcode.EyeRegion{U: .8, Width: .5, Height: 1}); err == nil {
		t.Fatal("an eye region outside the frame was accepted")
	}
	// With the source size known, a sphere's right eye keeps only the view's
	// region of it, centered on the eye.
	view, err := derived2DView(storage.PlaybackSession{Projection: "equirectangular_180", StereoLayout: "side_by_side"},
		transcode.Plan{EyeRegion: &transcode.EyeRegion{U: .5, Width: .5, Height: 1}, SourceWidth: 7200,
			SourceHeight: 3600, ExpectedWidth: 1920, ExpectedHeight: 960})
	if err != nil || view.Region.X != 3600+790 || view.Region.Width != 2020 || view.Region.Y != 1174 ||
		view.Region.Height != 1252 {
		t.Fatalf("right eye view region = %+v, %v", view.Region, err)
	}
}

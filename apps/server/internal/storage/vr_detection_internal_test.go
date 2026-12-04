package storage

import (
	"testing"
)

// TestVRDetectionRules covers each naming convention, the tag and VR library
// rules, and their precedence against probed metadata.
func TestVRDetectionRules(t *testing.T) {
	t.Parallel()
	const wide, wideHeight = 5760, 2880
	tests := []struct {
		name                       string
		path                       string
		width, height              int64
		probeProjection, probe3D   string
		evidence                   vrEvidence
		kind, projection, stereo   string
		lens                       string
		horizontalFOV, verticalFOV float64
		origin                     string
		confidence                 float64
	}{
		// Filenames.
		{name: "slr lr 180", path: "SLR/Studio_Title_LR_180.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "slr 180 lr", path: "studio-title-180_LR.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "slr 7k 180 lr", path: "studio_title_7k_180_LR.mp4", width: 7260, height: 3630,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "3dv 360 square", path: "Scene_3dv_360.mp4", width: 4096, height: 4096,
			kind: "vr", projection: "equirectangular_360", stereo: "top_bottom", horizontalFOV: 360, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "existing vr180 marker", path: "VirtualTulip/clip.vr180.3630p.mp4", width: 5400, height: 2700,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "3dh with 2:1 frame", path: "Scene_3dh.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename_canvas", confidence: 0.5},
		{name: "3dv with square frame", path: "Scene_3dv.mp4", width: 4096, height: 4096,
			kind: "vr", projection: "equirectangular_360", stereo: "top_bottom", horizontalFOV: 360, verticalFOV: 180,
			origin: "filename_canvas", confidence: 0.5},
		{name: "3dh with 16:9 frame", path: "Scene_3dh.mp4", width: 3840, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "flat 3d film", path: "Avatar.2009.3D.HSBS.1080p.mkv", width: 1920, height: 1080,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		// Fisheye lenses.
		{name: "mkx200", path: "Studio_Scene_MKX200.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "fisheye_200", stereo: "side_by_side", lens: "MKX200", horizontalFOV: 200,
			verticalFOV: 200, origin: "filename", confidence: 0.6},
		{name: "mkx220", path: "Studio_Scene_MKX220_LR.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "fisheye_220", stereo: "side_by_side", lens: "MKX220", horizontalFOV: 220,
			verticalFOV: 220, origin: "filename", confidence: 0.6},
		{name: "vrca220", path: "Scene.VRCA220.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "fisheye_220", stereo: "side_by_side", lens: "VRCA220", horizontalFOV: 220,
			verticalFOV: 220, origin: "filename", confidence: 0.6},
		{name: "rf52", path: "Scene_RF52.mp4", width: 8192, height: 4096,
			kind: "vr", projection: "fisheye_190", stereo: "side_by_side", lens: "RF52", horizontalFOV: 190,
			verticalFOV: 190, origin: "filename", confidence: 0.6},
		{name: "fisheye190", path: "Scene_FISHEYE190.mp4", width: wide, height: wideHeight,
			kind: "vr", projection: "fisheye_190", stereo: "side_by_side", lens: "FISHEYE190", horizontalFOV: 190,
			verticalFOV: 190, origin: "filename", confidence: 0.6},
		// False positives stay flat.
		{name: "bare 180", path: "Scene_180.mp4", width: wide, height: wideHeight,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "title 360 degrees", path: "360 Degrees of Summer.mp4", width: wide, height: wideHeight,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "year and 1800", path: "Scene 1800 (2018).mp4", width: wide, height: wideHeight,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "2:1 flat video without evidence", path: "Marsh Runner - Episode 1 - WEBDL-2160p.mp4",
			width: 4320, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "studio name without marker", path: "something-sweet-8K.mp4", width: 7680, height: 3840,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		// The tag rule.
		{name: "tag with 2:1 frame", path: "something-sweet-8K.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "tag", confidence: 0.7},
		{name: "tag with square frame", path: "mono-scene.mp4", width: 4096, height: 4096,
			evidence: vrEvidence{Tag: "180°"},
			kind:     "vr", projection: "equirectangular_180", stereo: "mono", horizontalFOV: 180, verticalFOV: 180,
			origin: "tag", confidence: 0.7},
		{name: "tag with square frame and 360", path: "scene_360.mp4", width: 4096, height: 4096,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "equirectangular_360", stereo: "top_bottom", horizontalFOV: 360, verticalFOV: 180,
			origin: "tag", confidence: 0.7},
		// A bare 360, a mono word, or probed mono is not a real 360 signal:
		// a 2:1 frame stays side-by-side VR180.
		{name: "tag with 2:1 frame and bare 360", path: "360 Degrees of Summer.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "tag", confidence: 0.7},
		{name: "library with 2:1 frame and mono word", path: "scene_mono.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "library with 2:1 frame and probed mono", path: "scene.mkv", width: 7680, height: 3840, probe3D: "mono",
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "explicit 360 on 2:1 frame", path: "scene_vr360.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "equirectangular_360", stereo: "mono", horizontalFOV: 360, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		// A stereo word the frame contradicts is dropped, not the evidence.
		{name: "tagged top-bottom word on 2:1 frame", path: "Studio_Scene_TB_8K.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "tag", confidence: 0.7},
		{name: "library side-by-side word on square frame", path: "Studio_Scene_LR.mp4", width: 4096, height: 4096,
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "mono", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "library side-by-side word, 360, square frame", path: "Studio_Scene_LR_mono_360.mp4", width: 4096,
			height: 4096, evidence: vrEvidence{Library: true},
			kind: "vr", projection: "equirectangular_360", stereo: "top_bottom", horizontalFOV: 360, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		// "mono" is no VR marker.
		{name: "mono 360 title at 16:9", path: "scene_mono_360.mp4", width: 3840, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		// Whole tokens only.
		{name: "vr1800 at 16:9", path: "Studio_vr1800.mp4", width: 3840, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "vr1800p at 16:9", path: "Studio.vr1800p.mp4", width: 3840, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "vr3600 at 16:9", path: "Studio vr3600.mp4", width: 3840, height: 2160,
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "hyphenated side-by-side", path: "clip_180_side-by-side.mp4", width: 5760, height: 2880,
			kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "filename", confidence: 0.55},
		{name: "tag with 16:9 frame", path: "trailer.mp4", width: 3840, height: 2160,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		{name: "tag with small 2:1 frame", path: "tiny.mp4", width: 1280, height: 640,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		// The VR library rule.
		{name: "library with 2:1 frame", path: "vxwz-7K-7260x3630.mp4", width: 7260, height: 3630,
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "library with square frame", path: "square.mp4", width: 2880, height: 2880,
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "mono", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "tag and library", path: "both.mp4", width: 7680, height: 3840,
			evidence: vrEvidence{Tag: "Virtual Reality", Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "tag_library", confidence: 0.8},
		{name: "library with probed packing", path: "packed.mkv", width: 7680, height: 3840, probe3D: "left_right",
			evidence: vrEvidence{Library: true},
			kind:     "vr", projection: "equirectangular_180", stereo: "side_by_side", horizontalFOV: 180, verticalFOV: 180,
			origin: "library", confidence: 0.6},
		{name: "library with 16:9 frame", path: "flat-in-vr-folder.mp4", width: 3840, height: 2160,
			evidence: vrEvidence{Library: true},
			kind:     "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default", confidence: 0.3},
		// Precedence: probed metadata and explicit filenames win.
		{name: "probed flat beats tag and library", path: "probed.mp4", width: 7680, height: 3840,
			probeProjection: "rectilinear", evidence: vrEvidence{Tag: "Virtual Reality", Library: true},
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "ffprobe", confidence: 0.98},
		{name: "probed 360 beats library", path: "probed.mp4", width: 7680, height: 3840,
			probeProjection: "equirectangular", evidence: vrEvidence{Library: true},
			kind: "vr", projection: "equirectangular_360", stereo: "mono", horizontalFOV: 360, verticalFOV: 180,
			origin: "ffprobe", confidence: 0.9},
		{name: "unknown probe stays flat", path: "probed.mp4", width: 7680, height: 3840,
			probeProjection: "vendor_custom", evidence: vrEvidence{Library: true},
			kind: "flat", projection: "rectilinear", stereo: "mono", origin: "ffprobe_unknown", confidence: 0.2},
		{name: "filename beats tag", path: "Studio_Scene_MKX200.mp4", width: wide, height: wideHeight,
			evidence: vrEvidence{Tag: "Virtual Reality"},
			kind:     "vr", projection: "fisheye_200", stereo: "side_by_side", lens: "MKX200", horizontalFOV: 200,
			verticalFOV: 200, origin: "filename", confidence: 0.6},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inspection := InspectionResult{Width: test.width, Height: test.height, Projection: test.probeProjection,
				StereoMode: test.probe3D}
			got := inferPresentationWithEvidence(inspection, test.path, test.evidence)
			if got.Kind != test.kind || got.Projection != test.projection || got.StereoLayout != test.stereo ||
				got.LensProfile != test.lens || got.HorizontalFOV != test.horizontalFOV ||
				got.VerticalFOV != test.verticalFOV || got.EvidenceOrigin != test.origin ||
				got.Confidence != test.confidence {
				t.Fatalf("inference = %#v", got)
			}
			if got.Kind == "vr" {
				// Every inferred VR presentation must decode to valid rendering
				// metadata, fisheye lenses included.
				rendering := defaultPresentationRendering(got.Projection, got.StereoLayout, got.EyeOrder,
					got.LensProfile, got.HorizontalFOV, got.VerticalFOV)
				if err := validatePresentationRendering(rendering, got.Projection, got.HorizontalFOV,
					got.VerticalFOV); err != nil {
					t.Fatalf("inferred presentation has invalid rendering: %v %#v", err, rendering)
				}
				if label := renditionLabel(inspection, got); label == "" || label[:2] != "VR" {
					t.Fatalf("VR rendition label = %q", label)
				}
			}
		})
	}
}

func TestFisheyeLensRenderingKeepsMKX200Calibration(t *testing.T) {
	t.Parallel()
	mkx200 := defaultPresentationRendering("fisheye_200", "side_by_side", "unspecified", "MKX200", 200, 200)
	if mkx200.LeftLens.Model != "equidistant_v1" || mkx200.LeftLens.Version != "mkx200-v1" {
		t.Fatalf("MKX200 lost its calibration: %#v", mkx200.LeftLens)
	}
	for _, lens := range []string{"MKX220", "VRCA220", "RF52", "FISHEYE190"} {
		rendering := defaultPresentationRendering("fisheye_220", "side_by_side", "unspecified", lens, 220, 220)
		if rendering.LeftLens.Model != "equidistant_v1" || rendering.LeftLens.Version != "1" {
			t.Fatalf("%s lens = %#v", lens, rendering.LeftLens)
		}
		if err := validatePresentationRendering(rendering, "fisheye_220", 220, 220); err != nil {
			t.Fatalf("%s rendering is invalid: %v", lens, err)
		}
	}
}

func TestVRFrameShapes(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int64{{1280, 720}, {1920, 1080}, {2560, 1440}, {3840, 2160}, {5120, 2880}, {7680, 4320},
		{1280, 640}, {1080, 1080}} {
		if shape := vrFrameShape(size[0], size[1]); shape != "" {
			t.Fatalf("%dx%d is %q", size[0], size[1], shape)
		}
	}
	for _, size := range [][2]int64{{3840, 1920}, {5400, 2700}, {5760, 2880}, {7260, 3630}, {8192, 4096}} {
		if shape := vrFrameShape(size[0], size[1]); shape != "wide" {
			t.Fatalf("%dx%d is %q", size[0], size[1], shape)
		}
	}
	for _, size := range [][2]int64{{2048, 2048}, {2880, 2880}, {4096, 4096}} {
		if shape := vrFrameShape(size[0], size[1]); shape != "square" {
			t.Fatalf("%dx%d is %q", size[0], size[1], shape)
		}
	}
}

func TestVRTagNamesConfiguration(t *testing.T) {
	t.Parallel()
	database := &Database{}
	if names := database.VRTagNames(); len(names) != 2 || names[0] != "Virtual Reality" || names[1] != "180°" {
		t.Fatalf("default VR tag names = %v", names)
	}
	database.SetVRTagNames([]string{" VR ", "vr", "", "Oculus"})
	if names := database.VRTagNames(); len(names) != 2 || names[0] != "VR" || names[1] != "Oculus" {
		t.Fatalf("configured VR tag names = %v", names)
	}
	database.SetVRTagNames([]string{})
	if keys := database.vrTagKeys(); len(keys) != 0 {
		t.Fatalf("an empty list did not turn the tag rule off: %v", keys)
	}
}

func TestContradictedStereoWordIsRecordedInTheEvidenceValue(t *testing.T) {
	t.Parallel()
	inference := inferPresentationWithEvidence(InspectionResult{Width: 7680, Height: 3840}, "Studio_Scene_TB_8K.mp4",
		vrEvidence{Tag: "Virtual Reality"})
	if inference.EvidenceValue != "equirectangular_180; ignored top_bottom word" {
		t.Fatalf("evidence value = %q", inference.EvidenceValue)
	}
}

// Weaker evidence never replaces stronger evidence for the same bytes, and
// a review always holds.
func TestIncomingProjectionPrecedence(t *testing.T) {
	t.Parallel()
	stored := func(origin, review string) lockedProjection {
		return lockedProjection{found: true, evidence: origin != "", origin: origin, review: review}
	}
	tests := []struct {
		name      string
		stored    lockedProjection
		incoming  string
		sameBytes bool
		want      bool
	}{
		{"reprobe without metadata keeps probed", stored("ffprobe", "pending"), "technical_default", true, false},
		{"plain replica keeps filename", stored("filename", "pending"), "technical_default", true, false},
		{"tag never replaces filename", stored("filename", "pending"), "tag", true, false},
		{"filename replaces the default", stored("technical_default", "pending"), "filename", true, true},
		{"probe replaces filename", stored("filename", "pending"), "ffprobe", true, true},
		{"tag in a VR library replaces a tag", stored("tag", "pending"), "tag_library", true, true},
		{"rule evidence is derived again", stored("tag_library", "pending"), "technical_default", true, true},
		{"manual holds for the same bytes", stored("manual", "accepted"), "ffprobe", true, false},
		{"manual goes with new bytes", stored("manual", "accepted"), "technical_default", false, true},
		{"new bytes replace probed", stored("ffprobe", "pending"), "technical_default", false, true},
		{"review holds over new bytes", stored("technical_default", "accepted"), "ffprobe", false, false},
		{"no evidence yet", stored("", ""), "technical_default", true, true},
	}
	for _, test := range tests {
		if got := incomingProjectionWins(test.stored, test.incoming, test.sameBytes); got != test.want {
			t.Fatalf("%s: incoming wins = %t, want %t", test.name, got, test.want)
		}
	}
}

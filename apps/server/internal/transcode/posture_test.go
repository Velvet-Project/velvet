package transcode

import "testing"

func TestImmersivePresentationAgreesForPackedStereoAndEquirectangular(t *testing.T) {
	t.Parallel()
	if ImmersivePresentation("flat", "rectilinear", "mono") {
		t.Fatal("flat mono is not immersive")
	}
	if ImmersivePresentation("flat", "rectilinear", "") {
		t.Fatal("an unset stereo layout is not packed")
	}
	if !ImmersivePresentation("flat", "rectilinear", "side_by_side") {
		t.Fatal("packed stereo is immersive")
	}
	if !ImmersivePresentation("vr", "equirectangular_360", "mono") {
		t.Fatal("a 360 frame is immersive")
	}
	if !EquirectangularProjection("equirectangular") {
		t.Fatal("equirectangular is a sphere projection")
	}
}

func TestDerived2DFilterDoesNotCropMonoEquirectangular(t *testing.T) {
	t.Parallel()
	filter, err := Derived2DFilter(Presentation{Projection: "equirectangular_360", StereoLayout: "mono",
		HorizontalFOV: 360, VerticalFOV: 180}, Derived2DSize{})
	if err != nil {
		t.Fatal(err)
	}
	if filter == "null" || containsCrop(filter) {
		t.Fatalf("mono 360 filter = %q", filter)
	}
}

func containsCrop(filter string) bool {
	return len(filter) >= 4 && filter[:4] == "crop"
}

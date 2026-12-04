package application

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
)

// A remote worker never gets a Main10 class; a local device keeps its own.
func TestMain10ClassIsLocalOnly(t *testing.T) {
	proven := func(string, string, hwgraph.Operation) hwgraph.HEVCClass { return hwgraph.HEVC4K }
	class := localMain10Class(proven)
	if got := class("vaapi", "/dev/dri/renderD128", hwgraph.PlaybackTranscode); got != hwgraph.HEVC4K {
		t.Fatalf("local device = %s; want 4K", got)
	}
	remote := remotedevice.Selector("gpu1", "/dev/dri/renderD128")
	if got := class("vaapi", remote, hwgraph.PlaybackTranscode); got != hwgraph.HEVCNone {
		t.Fatalf("remote worker %q = %s; want none", remote, got)
	}
	if got := localMain10Class(nil)("vaapi", "/dev/dri/renderD128", hwgraph.PlaybackEncode); got != hwgraph.HEVCNone {
		t.Fatalf("no local prober = %s; want none", got)
	}
}

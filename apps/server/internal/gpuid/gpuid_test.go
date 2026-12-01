package gpuid

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/gpuid/gpuidtest"
)

func TestRenderNodeKeyIsItsPCIAddressAndIDs(t *testing.T) {
	root := t.TempDir()
	gpuidtest.DRM(t, root, "renderD128", "0000:00:02.0", "0x8086", "0xA780")
	key, ok := NewResolver(root).Key("vaapi", "/dev/dri/renderD128")
	if !ok || key != "pci:0000:00:02.0/8086:a780" {
		t.Fatalf("key = %q, %t", key, ok)
	}
}

func TestRenumberedNodeKeepsItsKeyAcrossBackends(t *testing.T) {
	before, after := t.TempDir(), t.TempDir()
	gpuidtest.DRM(t, before, "renderD128", "0000:03:00.0", "0x1002", "0x744c")
	gpuidtest.DRM(t, after, "renderD129", "0000:03:00.0", "0x1002", "0x744c")
	first, _ := NewResolver(before).Key("vaapi", "/dev/dri/renderD128")
	second, _ := NewResolver(after).Key("qsv", "/dev/dri/renderD129")
	if first == "" || first != second {
		t.Fatalf("renumbered GPU changed key: %q -> %q", first, second)
	}
}

func TestReplacedCardInTheSameSlotIsANewKey(t *testing.T) {
	before, after := t.TempDir(), t.TempDir()
	gpuidtest.DRM(t, before, "renderD128", "0000:00:02.0", "0x8086", "0x4680")
	gpuidtest.DRM(t, after, "renderD128", "0000:00:02.0", "0x8086", "0xa780")
	first, _ := NewResolver(before).Key("vaapi", "/dev/dri/renderD128")
	second, _ := NewResolver(after).Key("vaapi", "/dev/dri/renderD128")
	if first == second {
		t.Fatalf("a different GPU in the same slot kept key %q", first)
	}
}

func TestNVIDIAKeyIsItsUUID(t *testing.T) {
	root := t.TempDir()
	gpuidtest.NVIDIA(t, root, "0000:01:00.0", "0", "GPU-11111111-2222-3333-4444-555555555555")
	resolver := NewResolver(root)
	for _, backend := range []string{"nvidia", "cuda", "nvenc"} {
		if key, ok := resolver.Key(backend, "0"); !ok || key != "nvidia:GPU-11111111-2222-3333-4444-555555555555" {
			t.Fatalf("%s key = %q, %t", backend, key, ok)
		}
	}
	if key, ok := resolver.Key("nvidia", "1"); ok {
		t.Fatalf("absent minor 1 resolved to %q", key)
	}
}

func TestDevicesWithoutAStableIdentityHaveNoKey(t *testing.T) {
	resolver := NewResolver(t.TempDir())
	for _, selector := range [][2]string{{"vaapi", "/dev/dri/renderD128"}, {"videotoolbox", ""},
		{"v4l2m2m", ""}, {"amf", "0"}, {"nvidia", "0"}, {"vaapi", "../../etc"}} {
		if key, ok := resolver.Key(selector[0], selector[1]); ok {
			t.Fatalf("%v resolved to %q", selector, key)
		}
	}
}

func TestForgetReadsTheTreeAgain(t *testing.T) {
	root := t.TempDir()
	resolver := NewResolver(root)
	if _, ok := resolver.Key("vaapi", "/dev/dri/renderD128"); ok {
		t.Fatal("empty tree resolved")
	}
	gpuidtest.DRM(t, root, "renderD128", "0000:00:02.0", "0x8086", "0xa780")
	if _, ok := resolver.Key("vaapi", "/dev/dri/renderD128"); ok {
		t.Fatal("answer was not cached")
	}
	resolver.Forget()
	if _, ok := resolver.Key("vaapi", "/dev/dri/renderD128"); !ok {
		t.Fatal("Forget did not re-read")
	}
}

func TestEmptyNeverResolves(t *testing.T) {
	if key, ok := Empty().Key("vaapi", "/dev/dri/renderD128"); ok {
		t.Fatalf("Empty resolved %q", key)
	}
}

func TestUseSwapsTheDefault(t *testing.T) {
	replacement := NewResolver(t.TempDir())
	restore := Use(replacement)
	if Default() != replacement {
		t.Fatal("Use did not swap")
	}
	restore()
	if Default() == replacement {
		t.Fatal("restore did not swap back")
	}
}

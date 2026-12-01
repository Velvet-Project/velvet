package hwgraph

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/gpuid/gpuidtest"
)

func TestStableSelectorsMatchWhateverNodeTheGPUHasNow(t *testing.T) {
	root := t.TempDir()
	gpuidtest.DRM(t, root, "renderD129", "0000:00:02.0", "0x8086", "0xa780")
	gpuidtest.NVIDIA(t, root, "0000:01:00.0", "0", "GPU-aaaa")
	t.Cleanup(gpuid.Use(gpuid.NewResolver(root)))
	for _, test := range []struct {
		value   string
		backend Backend
		runtime string
		want    bool
	}{
		{"vaapi:pci:0000:00:02.0", VAAPI, "/dev/dri/renderD129", true},
		{"qsv:pci:0000:00:02.0/8086:a780", QSV, "/dev/dri/renderD129", true},
		{"vaapi:pci:0000:00:02.0/8086:4680", VAAPI, "/dev/dri/renderD129", false},
		{"vaapi:pci:0000:03:00.0", VAAPI, "/dev/dri/renderD129", false},
		{"nvidia:GPU-aaaa", NVIDIA, "0", true},
		{"nvidia:GPU-bbbb", NVIDIA, "0", false},
		{"vaapi:/dev/dri/renderD129", VAAPI, "/dev/dri/renderD129", true},
	} {
		selector, err := ParseDeviceSelector(test.value)
		if err != nil {
			t.Fatal(err)
		}
		if got := selector.Matches(test.backend, test.runtime); got != test.want {
			t.Fatalf("%s matches %s %s = %t; want %t", test.value, test.backend, test.runtime, got, test.want)
		}
	}
}

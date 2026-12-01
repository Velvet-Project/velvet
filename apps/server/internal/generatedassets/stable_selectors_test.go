package generatedassets

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/gpuid/gpuidtest"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// A configured pci: or GPU- selector that names no sensed device (a GPU the
// container hides or renumbers) is logged once at warm-up; one that matches
// is not.
func TestWarmUpWarnsOfStableSelectorsThatMatchNoDevice(t *testing.T) {
	root := t.TempDir()
	gpuidtest.DRM(t, root, "renderD128", "0000:00:02.0", "0x8086", "0xa780")
	gpuidtest.NVIDIA(t, root, "0000:01:00.0", "0", "GPU-aaaa")
	t.Cleanup(gpuid.Use(gpuid.NewResolver(root)))
	logs := captureWarnings(t)
	parse := func(value string) hwgraph.DeviceSelector {
		selector, err := hwgraph.ParseDeviceSelector(value)
		if err != nil {
			t.Fatal(err)
		}
		return selector
	}
	service, _ := newTwoDeviceService(t, Config{
		HardwareDevices: []hwgraph.DeviceSelector{parse("vaapi:pci:0000:00:02.0"), parse("nvidia:GPU-aaaa"),
			parse("nvidia:GPU-bbbb"), parse("qsv:pci:0000:03:00.0")},
		BackgroundDevice: parse("qsv:pci:0000:03:00.0")})
	(&fakeProber{}).install(t, service)
	service.WarmGraphProbes(context.Background())
	_ = service.CloseGraphProbes() // waits for the warm-up
	output := logs.String()
	for _, missing := range []string{"nvidia:GPU-bbbb", "qsv:pci:0000:03:00.0"} {
		if strings.Count(output, "selector="+missing) != 1 {
			t.Fatalf("want one warning for %s:\n%s", missing, output)
		}
	}
	for _, matched := range []string{"vaapi:pci:0000:00:02.0", "nvidia:GPU-aaaa"} {
		if strings.Contains(output, "selector="+matched) {
			t.Fatalf("a matching selector %s was warned about:\n%s", matched, output)
		}
	}
}

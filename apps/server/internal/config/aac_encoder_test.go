package config

import "testing"

// TestLoadAACEncoder covers VELVET_AAC_ENCODER: FFmpeg's own aac by default,
// an explicit libfdk_aac opt-in, and the values Load refuses.
func TestLoadAACEncoder(t *testing.T) {
	configuration, err := Load()
	if err != nil || configuration.AACEncoder != "aac" {
		t.Fatalf("default AAC encoder = %q, %v; want aac", configuration.AACEncoder, err)
	}
	for _, value := range []string{"libfdk_aac", "LIBFDK_AAC", " libfdk_aac "} {
		t.Setenv("VELVET_AAC_ENCODER", value)
		if configuration, err = Load(); err != nil || configuration.AACEncoder != "libfdk_aac" {
			t.Fatalf("VELVET_AAC_ENCODER=%q gives %q, %v", value, configuration.AACEncoder, err)
		}
	}
	t.Setenv("VELVET_AAC_ENCODER", "aac")
	if configuration, err = Load(); err != nil || configuration.AACEncoder != "aac" {
		t.Fatalf("VELVET_AAC_ENCODER=aac gives %q, %v", configuration.AACEncoder, err)
	}
	for _, value := range []string{"fdk", "aac_at", "libfdk-aac"} {
		t.Setenv("VELVET_AAC_ENCODER", value)
		if _, err := Load(); err == nil {
			t.Fatalf("Load() accepted VELVET_AAC_ENCODER=%q", value)
		}
	}
}

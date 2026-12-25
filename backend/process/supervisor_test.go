package process

import (
	"testing"
	"time"

	"levilamina-server-manager/backend/models"
)

func TestParseTickMetrics_DoesNotFabricateMSPTFromTPS(t *testing.T) {
	ps := NewProcessSupervisor()
	ps.status = models.StatusOnline

	ps.parseTickMetrics("[INFO] [Perf] Current TPS: 20.0")
	tps, mspt, measured := ps.GetTickMetrics()
	if !measured || tps == nil || *tps != 20.0 {
		t.Fatalf("expected TPS=20.0 measured=true, got tps=%v measured=%v", tps, measured)
	}
	if mspt != nil {
		t.Fatalf("expected MSPT to remain nil when only TPS is reported, got %v", *mspt)
	}
}

func TestParseTickMetrics_ClampsTPSAndRejectsChat(t *testing.T) {
	ps := NewProcessSupervisor()
	ps.status = models.StatusOnline

	ps.parseTickMetrics("[INFO] [Perf] TPS: 24.5")
	tps, _, measured := ps.GetTickMetrics()
	if !measured || tps == nil || *tps != 20.0 {
		t.Fatalf("expected TPS clamped to 20.0, got %v", tps)
	}

	// Player chat and prose without ':'/'=' must not overwrite telemetry.
	ps.parseTickMetrics("[INFO] <Steve> TPS: 5.0")
	ps.parseTickMetrics("[INFO] tps 3 is bad")
	tps, _, _ = ps.GetTickMetrics()
	if tps == nil || *tps != 20.0 {
		t.Fatalf("expected chat/prose to be ignored and TPS to stay 20.0, got %v", tps)
	}
}

func TestParseTickMetrics_MSPTIndependentAndLagWarning(t *testing.T) {
	ps := NewProcessSupervisor()
	ps.status = models.StatusOnline

	ps.parseTickMetrics("[INFO] [Profiler] Avg MSPT: 12.4 ms")
	tps, mspt, measured := ps.GetTickMetrics()
	if !measured || mspt == nil || *mspt != 12.4 {
		t.Fatalf("expected MSPT=12.4, got mspt=%v measured=%v", mspt, measured)
	}
	if tps != nil {
		t.Fatalf("expected TPS to remain nil when only MSPT is reported, got %v", *tps)
	}

	// Combined line captures both independently.
	ps.parseTickMetrics("[INFO] [LeviOptimize] TPS: 19.5 | MSPT: 24.2 ms")
	tps, mspt, _ = ps.GetTickMetrics()
	if tps == nil || *tps != 19.5 || mspt == nil || *mspt != 24.2 {
		t.Fatalf("expected TPS=19.5 MSPT=24.2, got tps=%v mspt=%v", tps, mspt)
	}

	// Lag warning estimates both.
	ps.parseTickMetrics("Running 500ms behind, skipping 10 tick(s)")
	tps, mspt, _ = ps.GetTickMetrics()
	if tps == nil || *tps != 10.0 || mspt == nil || *mspt != 100.0 {
		t.Fatalf("expected TPS=10.0 MSPT=100.0 from lag warning, got tps=%v mspt=%v", tps, mspt)
	}

	// Stale samples expire cleanly.
	ps.lastTPSTime = time.Now().Add(-20 * time.Second)
	ps.lastMSPTTime = time.Now().Add(-20 * time.Second)
	tps, mspt, measured = ps.GetTickMetrics()
	if measured || tps != nil || mspt != nil {
		t.Fatalf("expected stale metrics to expire, got tps=%v mspt=%v measured=%v", tps, mspt, measured)
	}
}

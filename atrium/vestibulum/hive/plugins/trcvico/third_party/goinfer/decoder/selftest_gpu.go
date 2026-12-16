package decoder

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	probeCosineFloor = 0.995
	probeRelL2Ceil   = 0.10
)

var probeMeasured = map[string]bool{"cuda": true, "webgpu": true, "metal": true}

func gpuProbeAfterResident(m *Model) (SelfTestResult, bool) {
	backend := strings.SplitN(m.be.Name(), ":", 2)[0]
	if !probeMeasured[backend] || m.noSelfTest || SelfTestsSkipped() {
		return SelfTestResult{}, false
	}
	if eligible, ok := m.be.(interface{ SelfTestEligible() (bool, string) }); ok {
		if allowed, reason := eligible.SelfTestEligible(); !allowed {
			r := SelfTestResult{Backend: backend, Status: SelfTestSkipped, Note: reason}
			RecordSelfTest(r)
			return r, true
		}
	}
	r := probeLoadedModel(m, backend)
	RecordSelfTest(r)
	if r.Status == SelfTestSkipped || strings.Contains(r.Note, "prefill not tested:") {
		selfTestWarn("WARN: self-test: " + r.Summary())
	}
	return r, true
}

func probeStandalone(backend string) SelfTestResult {
	r := SelfTestResult{Backend: backend, Status: SelfTestSkipped, Note: "GPU self-test requires a loaded model"}
	RecordSelfTest(r)
	return r
}

func probeLoadedModel(m *Model, backend string) (r SelfTestResult) {
	start := time.Now()
	r = SelfTestResult{Backend: backend, Status: SelfTestDeclined}
	defer func() { r.Elapsed = time.Since(start) }()
	precision := m.Quant()
	if reporter, ok := m.resident.(ResidentQuantReporter); ok && reporter.ResidentQuant() != "" {
		precision = reporter.ResidentQuant()
	} else if residentQuantLabel(backend, m.Quant()) != m.Quant() {
		precision = "int4"
	}
	if precision != m.Quant() {
		r.Status = SelfTestSkipped
		r.Note = "resident precision differs from model precision"
		return r
	}
	cpu, err := NewBackend("cpu")
	if err != nil {
		r.Mismatches = []string{fmt.Sprintf("initialize CPU reference: %v", err)}
		return r
	}
	defer cpu.Close()
	reference := *m
	reference.be, reference.resident = cpu, nil
	positions := 8
	if cap := m.ResidentContextCap(); cap > 0 && cap < positions {
		positions = cap
	}
	if cfg := m.Config(); cfg != nil && cfg.MaxPositions > 0 && cfg.MaxPositions < positions {
		positions = cfg.MaxPositions
	}
	_, _, _, _, _, _, vocab := m.Dims()
	if positions <= 0 || vocab <= 0 {
		r.Mismatches = []string{"invalid model dimensions for GPU self-test"}
		return r
	}
	prompt := make([]int, positions)
	for i := range prompt {
		prompt[i] = (i*37 + 3) % vocab
	}
	rf := m.resident
	rf.Reset()
	defer rf.Reset()
	cache := reference.NewCache(positions)
	for i, token := range prompt {
		expected, err := reference.forward(token, cache)
		if err != nil {
			r.Mismatches = []string{fmt.Sprintf("CPU reference: %v", err)}
			return r
		}
		actual, err := rf.Forward(m.embedResident(token), i)
		if err != nil {
			r.Mismatches = []string{fmt.Sprintf("GPU forward: %v", err)}
			return r
		}
		if mismatch := probeLogitMismatch(actual, expected); mismatch != "" {
			r.Status = SelfTestWarning
			r.Note = "continuing GPU resident path; output may be inaccurate"
			r.Mismatches = []string{fmt.Sprintf("GPU decode differs from CPU at position %d: %s", i, mismatch)}
			return r
		}
	}
	if prefill, ok := rf.(Prefiller); ok {
		rf.Reset()
		embeddings := make([][]float32, positions)
		for i, token := range prompt {
			embeddings[i] = m.embedResident(token)
		}
		actual, err := prefill.PrefillLast(context.Background(), embeddings, 0)
		if err != nil {
			r.Note = "prefill not tested: " + err.Error()
		} else {
			expected, err := reference.prefillLogits(context.Background(), prompt, reference.NewCache(positions))
			if err != nil {
				r.Mismatches = []string{fmt.Sprintf("CPU prefill reference: %v", err)}
				return r
			}
			if mismatch := probeLogitMismatch(actual, expected); mismatch != "" {
				r.Status = SelfTestWarning
				r.Note = "continuing GPU resident path; output may be inaccurate"
				r.Mismatches = []string{"GPU prefill differs from CPU: " + mismatch}
				return r
			}
		}
	}
	r.Status = SelfTestPass
	note := fmt.Sprintf("compared loaded model over %d positions", positions)
	if r.Note != "" {
		note += "; " + r.Note
	}
	r.Note = note
	return r
}

func probeLogitMismatch(actual, expected []float32) string {
	if len(actual) == 0 || len(actual) != len(expected) {
		return fmt.Sprintf("logit counts GPU=%d CPU=%d", len(actual), len(expected))
	}
	var dot, actualNorm, expectedNorm, delta float64
	for i, a := range actual {
		x, y := float64(a), float64(expected[i])
		if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) {
			return fmt.Sprintf("non-finite logit at index %d", i)
		}
		dot += x * y
		actualNorm += x * x
		expectedNorm += y * y
		delta += (x - y) * (x - y)
	}
	if actualNorm == 0 || expectedNorm == 0 {
		return fmt.Sprintf("zero logit norm: GPU=%t CPU=%t", actualNorm == 0, expectedNorm == 0)
	}
	cosine := dot / math.Sqrt(actualNorm*expectedNorm)
	relL2 := math.Sqrt(delta / expectedNorm)
	if cosine < probeCosineFloor || relL2 > probeRelL2Ceil {
		return fmt.Sprintf("cosine %.6f (minimum %.3f), relative L2 %.6f (maximum %.2f)",
			cosine, probeCosineFloor, relL2, probeRelL2Ceil)
	}
	return ""
}

func describeProbe(r SelfTestResult) string {
	return "startup self-test declined this backend: " + strings.Join(r.Mismatches, "; ")
}

var probeGPUConfigMutator func(string, []byte) []byte

func resetSelfTestCaches() {
	selfTestMu.Lock()
	for key := range selfTestResults {
		if key != "cpu" {
			delete(selfTestResults, key)
		}
	}
	selfTestMu.Unlock()
}

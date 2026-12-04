package decoder

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

func TestMatchingProbeLogits(t *testing.T) {
	for _, test := range []struct {
		actual, expected []float32
		want             string
	}{
		{[]float32{1, 2}, []float32{1, 2}, ""},
		{[]float32{2, 4}, []float32{1, 2}, "cosine 1.000000 (minimum 0.995), relative L2 1.000000 (maximum 0.10)"},
		{[]float32{-1, 2}, []float32{1, 2}, "cosine 0.600000 (minimum 0.995), relative L2 0.894427 (maximum 0.10)"},
		{[]float32{1}, []float32{1, 2}, "logit counts GPU=1 CPU=2"},
		{[]float32{0, 0}, []float32{1, 2}, "zero logit norm: GPU=true CPU=false"},
		{[]float32{float32(math.NaN()), 1}, []float32{1, 2}, "non-finite logit at index 0"},
	} {
		if got := probeLogitMismatch(test.actual, test.expected); got != test.want {
			t.Errorf("probeLogitMismatch(%v, %v) = %q, want %q", test.actual, test.expected, got, test.want)
		}
	}
}

type modelReferenceResident struct {
	model  *Model
	cache  *KVCache
	bad    bool
	err    error
	resets int
	closed bool
}

func (r *modelReferenceResident) ContextCap() int { return 8 }
func (r *modelReferenceResident) Reset()          { r.resets++; r.cache = r.model.NewCache(8) }
func (r *modelReferenceResident) Close() error    { r.closed = true; return nil }
func (r *modelReferenceResident) TruncateTo(int)  {}
func (r *modelReferenceResident) UploadKV(int, int, []float32, []float32) error {
	return nil
}
func (r *modelReferenceResident) Forward(_ []float32, pos int) ([]float32, error) {
	if r.err != nil {
		return nil, r.err
	}
	if pos < 0 || pos >= r.ContextCap() || pos != r.cache.Pos() {
		return nil, fmt.Errorf("unexpected position %d", pos)
	}
	if r.bad && pos == 3 {
		return []float32{0}, nil
	}
	_, _, _, _, _, _, vocab := r.model.Dims()
	return r.model.forward((pos*37+3)%vocab, r.cache)
}
func (r *modelReferenceResident) ForwardN(_ [][]float32, _ int) ([][]float32, error) {
	return nil, fmt.Errorf("not used")
}

type decliningPrefillResident struct{ *modelReferenceResident }

func (r decliningPrefillResident) PrefillLast(context.Context, [][]float32, int) ([]float32, error) {
	return nil, fmt.Errorf("prefill unavailable")
}

type testPrefillResident struct {
	*modelReferenceResident
	badPrefill bool
}

func (r testPrefillResident) PrefillLast(_ context.Context, embeddings [][]float32, startPos int) ([]float32, error) {
	if r.badPrefill {
		return []float32{0}, nil
	}
	var logits []float32
	for i, embedding := range embeddings {
		var err error
		logits, err = r.Forward(embedding, startPos+i)
		if err != nil {
			return nil, err
		}
	}
	return logits, nil
}

type differentPrecisionResident struct{ *modelReferenceResident }

func (r differentPrecisionResident) ResidentQuant() string { return "other" }

type testCUDABackend struct {
	Backend
	resident *modelReferenceResident
}

func (b *testCUDABackend) Name() string { return "cuda" }
func (b *testCUDABackend) BuildResident(*Model) (ResidentForward, bool, error) {
	return b.resident, true, nil
}

func TestProbeLoadedModel(t *testing.T) {
	path := os.Getenv("VICO_SELFTEST_MODEL")
	if path == "" {
		t.Skip("set VICO_SELFTEST_MODEL to an approved local GGUF model")
	}
	model, err := Load(path, Options{Backend: "cpu", Quant: "int4", EmbedInt4: true})
	if err != nil {
		t.Fatal(err)
	}
	defer model.Close()
	resident := &modelReferenceResident{model: model}
	model.resident = resident
	result := probeLoadedModel(model, "test")
	if result.Status != SelfTestPass {
		t.Fatalf("matching model rejected: %+v", result)
	}
	if resident.resets != 2 {
		t.Fatalf("successful probe reset %d times, want 2", resident.resets)
	}
	resident.bad = true
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestWarning || result.OK() || !strings.Contains(result.Summary(), "continuing GPU resident path") || !strings.Contains(strings.Join(result.Mismatches, " "), "position 3") {
		t.Fatalf("decode mismatch was not reported as a warning: %+v", result)
	}
	if resident.resets != 4 {
		t.Fatalf("failed probe did not reset resident: %d", resident.resets)
	}
	resident.bad = false
	resident.err = fmt.Errorf("forward failed")
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestDeclined || !strings.Contains(strings.Join(result.Mismatches, " "), "forward failed") {
		t.Fatalf("forward error not reported: %+v", result)
	}
	resident.err = nil
	model.resident = decliningPrefillResident{resident}
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestPass || !strings.Contains(result.Note, "prefill unavailable") {
		t.Fatalf("prefill decline not reported: %+v", result)
	}
	model.resident = testPrefillResident{modelReferenceResident: resident}
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestPass {
		t.Fatalf("matching prefill rejected: %+v", result)
	}
	model.resident = testPrefillResident{modelReferenceResident: resident, badPrefill: true}
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestWarning || !strings.Contains(strings.Join(result.Mismatches, " "), "prefill") {
		t.Fatalf("prefill mismatch was not reported as a warning: %+v", result)
	}
	model.resident = differentPrecisionResident{resident}
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestSkipped || !strings.Contains(result.Note, "precision") {
		t.Fatalf("different precision not skipped: %+v", result)
	}

	var warnings []string
	oldWarn := selfTestWarn
	selfTestWarn = func(message string) { warnings = append(warnings, message) }
	defer func() { selfTestWarn = oldWarn }()

	mismatchResident := &modelReferenceResident{model: model, bad: true}
	target := *model
	target.resident = nil
	target.be = &testCUDABackend{Backend: model.be, resident: mismatchResident}
	target.withResidency()
	if target.resident != mismatchResident || mismatchResident.closed {
		t.Fatalf("mismatch disabled resident decoding: %s", target.DecodePath())
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "continuing GPU resident path") || !strings.Contains(warnings[0], "position 3") {
		t.Fatalf("missing mismatch warning: %v", warnings)
	}

	failedResident := &modelReferenceResident{model: model, err: fmt.Errorf("forward failed")}
	target.resident = nil
	target.be = &testCUDABackend{Backend: model.be, resident: failedResident}
	target.withResidency()
	if target.resident != nil || !failedResident.closed || !strings.Contains(target.resDecline, "forward failed") {
		t.Fatalf("forward error did not decline resident decoding: %s", target.DecodePath())
	}
}

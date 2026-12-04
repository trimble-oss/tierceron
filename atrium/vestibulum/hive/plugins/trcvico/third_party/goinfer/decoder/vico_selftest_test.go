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
		want             bool
	}{
		{[]float32{1, 2}, []float32{1, 2}, true},
		{[]float32{2, 4}, []float32{1, 2}, false},
		{[]float32{1}, []float32{1, 2}, false},
		{[]float32{0, 0}, []float32{1, 2}, false},
		{[]float32{float32(math.NaN()), 1}, []float32{1, 2}, false},
	} {
		if got := matchingProbeLogits(test.actual, test.expected); got != test.want {
			t.Errorf("matchingProbeLogits(%v, %v) = %t", test.actual, test.expected, got)
		}
	}
}

type modelReferenceResident struct {
	model  *Model
	cache  *KVCache
	bad    bool
	err    error
	resets int
}

func (r *modelReferenceResident) ContextCap() int { return 1 }
func (r *modelReferenceResident) Reset()          { r.resets++; r.cache = r.model.NewCache(1) }
func (r *modelReferenceResident) Close() error    { return nil }
func (r *modelReferenceResident) TruncateTo(int)  {}
func (r *modelReferenceResident) UploadKV(int, int, []float32, []float32) error {
	return nil
}
func (r *modelReferenceResident) Forward(_ []float32, pos int) ([]float32, error) {
	if r.err != nil {
		return nil, r.err
	}
	if pos != 0 {
		return nil, fmt.Errorf("unexpected position %d", pos)
	}
	if r.bad {
		return []float32{0}, nil
	}
	_, _, _, _, _, _, vocab := r.model.Dims()
	return r.model.forward(3%vocab, r.cache)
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
	return r.Forward(embeddings[0], startPos)
}

type differentPrecisionResident struct{ *modelReferenceResident }

func (r differentPrecisionResident) ResidentQuant() string { return "other" }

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
	if result.Status != SelfTestDeclined || !strings.Contains(strings.Join(result.Mismatches, " "), "differs") {
		t.Fatalf("incorrect model accepted: %+v", result)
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
	if result.Status != SelfTestDeclined || !strings.Contains(strings.Join(result.Mismatches, " "), "prefill") {
		t.Fatalf("incorrect prefill accepted: %+v", result)
	}
	model.resident = differentPrecisionResident{resident}
	result = probeLoadedModel(model, "test")
	if result.Status != SelfTestSkipped || !strings.Contains(result.Note, "precision") {
		t.Fatalf("different precision not skipped: %+v", result)
	}
}

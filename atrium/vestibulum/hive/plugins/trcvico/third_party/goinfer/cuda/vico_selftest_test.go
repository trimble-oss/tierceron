//go:build cuda

package cuda

import (
	"os"
	"strings"
	"testing"

	"github.com/townsendmerino/goinfer/decoder"
)

func TestVicoLoadedModelCUDA(t *testing.T) {
	path := os.Getenv("VICO_CUDA_SELFTEST_MODEL")
	if path == "" {
		t.Skip("set VICO_CUDA_SELFTEST_MODEL to a local GGUF model on a CUDA host")
	}

	model, err := decoder.Load(path, decoder.Options{Backend: "cuda", Quant: "int4", EmbedInt4: true})
	if err != nil {
		t.Fatal(err)
	}
	defer model.Close()

	if path := model.DecodePath(); !strings.HasPrefix(path, "cuda-resident") {
		t.Fatalf("model did not retain resident CUDA decode: %s", path)
	}
	for _, result := range decoder.SelfTestResults() {
		if result.Backend == "cuda" {
			if result.Status != decoder.SelfTestPass && result.Status != decoder.SelfTestWarning {
				t.Fatalf("CUDA self-test did not run successfully: %s", result.Summary())
			}
			t.Log(result.Summary())
			return
		}
	}
	t.Fatal("CUDA self-test did not run")
}

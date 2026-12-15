# Vico's local goinfer

This is the production source needed by Vico from goinfer v0.22.0, including
the separately versioned CUDA module and its PTX kernels. It is not a complete
upstream distribution. The upstream MIT licenses are in this directory and
`cuda/`. No model weights, model fixtures, or tokenizer assets are included.

The GPU startup self-test is modified to compare the supplied loaded model's
resident decode against the CPU over up to eight token positions, and to check
batched prefill when available. It runs for each loaded model rather than
caching results per backend and quantization. It can add significant startup
time. A mismatch warns that GPU output may be inaccurate but retains the
resident path. A decode or reference execution error declines the resident
path; a prefill decline is reported and retains the sequential path. The comparison is skipped
and reported when resident precision differs from the CPU model. Hardware-only
self-tests without a loaded model are reported as skipped. This checks only the
supplied model and does not replace upstream's multi-architecture fixture
coverage. A mismatch reports cosine similarity and relative L2 error when
available. Real GPU validation is still required.

`trcvico/go.mod` replaces both goinfer modules with this directory. Go module
replacements are not inherited: each main module building Vico needs equivalent
replacements. Pendentive and pendentive-mutabilis use published Tierceron
module versions for their replacements; a Tierceron release and dependency
update are needed before they consume changes here. To return to upstream,
remove both goinfer replacements in every main module; upstream's model
fixtures and fixture-based self-test will then return.

The optional model-backed test uses an existing local model without copying it
into the source tree:

```
VICO_SELFTEST_MODEL=/path/to/model.gguf go test github.com/townsendmerino/goinfer/decoder -run 'TestMatchingProbeLogits|TestProbeLoadedModel'
```

The test uses a fake resident backed by CPU inference; it is not a GPU test.

On a CUDA host, run the real loaded-model test from the trcvico module:

```
GOWORK=off VICO_CUDA_SELFTEST_MODEL=/path/to/model.gguf go test -tags cuda github.com/townsendmerino/goinfer/cuda -run TestVicoLoadedModelCUDA -v
```

The test uses Vico's default GGUF int4 settings and fails if the resident CUDA
path is unavailable or the startup self-test cannot run. A mismatch is
reported as a warning while CUDA remains active.

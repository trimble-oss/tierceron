Vico: Broadcasts issues and recommended fixes to chat 
-- if fix accepted - applies fix
-- otherwise does nothing 

The model-free local goinfer modules and their loaded-model GPU self-test are
described in third_party/goinfer/README.md. Main modules building this plugin
must supply their own replacements for both goinfer modules.

In non-hardwired builds, model loading requires a CUDA-enabled build and a
visible NVIDIA GPU device. Without them, Vico starts in direct-query mode without loading model weights,
initializing CUDA, or running the model-ready/training hook. Device detection
reads /dev/nvidiaN character devices and honors CUDA_VISIBLE_DEVICES and
NVIDIA_VISIBLE_DEVICES values that hide all GPUs.

Hardwired builds bypass GPU detection and use the existing model-loading path,
including the configured backend and its normal CUDA/CPU selection behavior.
They do not force CPU inference or suppress model-loading errors.

The diagnostics server, hub-client broker, and deployment-specific direct-query
handlers remain available. Model-dependent prompts return FailedPrecondition
with guidance to use direct queries. Deterministic logging directives remain
available without inference. GPU detection errors are reported as startup
failures, not silently treated as a missing GPU.





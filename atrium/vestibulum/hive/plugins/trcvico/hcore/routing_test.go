package hcore

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/townsendmerino/goinfer/chat"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/plugincoreopts"
	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-core/v2/identity"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestInitLocalModelSkipsModelConfigurationWithoutGPU(t *testing.T) {
	oldConfig, oldModel, oldGPUAvailable := configContext, localModel, localGPUAvailable
	oldHardwired := plugincoreopts.BuildOptions.IsPluginHardwired
	t.Cleanup(func() {
		configContext, localModel, localGPUAvailable = oldConfig, oldModel, oldGPUAvailable
		plugincoreopts.BuildOptions.IsPluginHardwired = oldHardwired
	})
	plugincoreopts.BuildOptions.IsPluginHardwired = func() bool { return false }
	var logs bytes.Buffer
	settings := map[string]any{"local_model_path": false}
	configContext = &tccore.ConfigContext{Config: &settings, Log: log.New(&logs, "", 0)}
	localModel = nil
	localGPUAvailable = func() (bool, error) { return false, nil }
	if err := initLocalModel(); err != nil {
		t.Fatalf("direct-query startup accessed model configuration: %v", err)
	}
	if localModel != nil || !strings.Contains(logs.String(), "direct-query mode enabled") {
		t.Fatalf("model=%v logs=%s", localModel, logs.String())
	}

	localGPUAvailable = func() (bool, error) { return true, nil }
	if err := initLocalModel(); err == nil || !strings.Contains(err.Error(), "invalid local_model_path") {
		t.Fatalf("GPU startup did not follow model configuration path: %v", err)
	}

	probeErr := errors.New("GPU device access denied")
	localGPUAvailable = func() (bool, error) { return false, probeErr }
	if err := initLocalModel(); !errors.Is(err, probeErr) {
		t.Fatalf("GPU probe failure was hidden: %v", err)
	}
}

func TestInitLocalModelHardwiredBypassesGPUDetection(t *testing.T) {
	oldConfig, oldModel, oldGPUAvailable := configContext, localModel, localGPUAvailable
	oldHardwired := plugincoreopts.BuildOptions.IsPluginHardwired
	t.Cleanup(func() {
		configContext, localModel, localGPUAvailable = oldConfig, oldModel, oldGPUAvailable
		plugincoreopts.BuildOptions.IsPluginHardwired = oldHardwired
	})
	plugincoreopts.BuildOptions.IsPluginHardwired = func() bool { return true }
	localGPUAvailable = func() (bool, error) {
		t.Fatal("hardwired startup attempted GPU detection")
		return false, nil
	}
	settings := map[string]any{"local_model_path": false}
	configContext = &tccore.ConfigContext{Config: &settings, Log: log.New(&bytes.Buffer{}, "", 0)}
	localModel = nil
	if err := initLocalModel(); err == nil || !strings.Contains(err.Error(), "invalid local_model_path") {
		t.Fatalf("hardwired startup did not follow model configuration path: %v", err)
	}
}

func TestNaturalLanguageWithoutModelSkipsPromptFramework(t *testing.T) {
	oldModel, oldBuilder, oldResolver := localModel, localModelRoutePromptBuilder, localModelRoutePromptResolver
	t.Cleanup(func() {
		localModel, localModelRoutePromptBuilder, localModelRoutePromptResolver = oldModel, oldBuilder, oldResolver
	})
	localModel = nil
	localModelRoutePromptResolver = nil
	localModelRoutePromptBuilder = func(string) []chat.Turn {
		t.Fatal("direct-query mode attempted model prompt construction")
		return nil
	}
	_, err := RouteLocalModelPrompt("inspect the pipeline")
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "use direct queries") {
		t.Fatalf("unexpected natural-language rejection: %v", err)
	}
	localModelRoutePromptResolver = func(string) (string, bool) { return "direct result", true }
	if result, err := RouteLocalModelPrompt("explicit logging directive"); err != nil || result != "direct result" {
		t.Fatalf("deterministic routing unavailable: result=%q error=%v", result, err)
	}
}

func TestDefaultRouterTrainingFailsClosedWithoutTargetContracts(t *testing.T) {
	router := NewRouter(nil, nil)
	if err := router.Train(); err != nil {
		t.Fatalf("Train() error = %v", err)
	}
	if turns := router.BuildTurns("inspect worker"); len(turns) != 2 || turns[0].Role != "system" || turns[1].Content != "inspect worker" {
		t.Fatalf("unexpected default turns: %#v", turns)
	}
	plan, err := router.ParsePlan(`{"target":"worker","transport":"trcshtalk_diagnostic","supported":true}`)
	if err != nil {
		t.Fatalf("ParsePlan() error = %v", err)
	}
	if plan.Supported {
		t.Fatalf("default router accepted undeclared target: %#v", plan)
	}
}

func TestDefaultRouterResolvesExplicitLoggingDirectives(t *testing.T) {
	router := NewRouter(nil, nil)
	encoded, ok := router.ResolveLoggingPrompt("turn off logging for worker")
	if !ok {
		t.Fatal("expected explicit logging directive to resolve")
	}
	plan, err := router.ParsePlan(encoded)
	if err != nil {
		t.Fatalf("ParsePlan() error = %v", err)
	}
	if !plan.Supported || plan.Target != "worker" || plan.Transport != "logging_directive" || plan.LoggingAction != "stop" {
		t.Fatalf("unexpected logging plan: %#v", plan)
	}
	if _, ok := router.ResolveLoggingPrompt("turn off logging"); ok {
		t.Fatal("directive without explicit target resolved")
	}
}

func TestDefaultRouterCanonicalizesLoggingStatusAndFallback(t *testing.T) {
	router := NewRouter(nil, nil)
	plan, err := router.ParsePlan(`{"target":"worker","support_status":"off","diagnostic":"WORKER","supported":false}`)
	if err != nil {
		t.Fatalf("ParsePlan() error = %v", err)
	}
	if !plan.Supported || plan.Transport != "logging_directive" || plan.LoggingAction != "stop" || plan.Diagnostic != "" {
		t.Fatalf("unexpected canonical logging plan: %#v", plan)
	}
	normalized, err := router.NormalizeResponse("not json")
	if err != nil {
		t.Fatalf("NormalizeResponse() error = %v", err)
	}
	if normalized == "" {
		t.Fatal("fallback response was empty")
	}
}

func TestDefaultRouteAuthorizerRequiresHubClientForLogging(t *testing.T) {
	routingResults, ok := defaultRouter.ResolveLoggingPrompt("turn off logging for worker")
	if !ok {
		t.Fatal("expected deterministic logging directive")
	}
	if err := defaultLocalModelRouteAuthorizer(context.Background(), routingResults); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("error = %v, want permission denied", err)
	}
	hubClientContext := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		hubClientPodMetadataKey, "worker-0",
		hubClientStatefulSetMetadataKey, "worker",
		hubClientPluginsMetadataKey, "worker",
	))
	if err := defaultLocalModelRouteAuthorizer(hubClientContext, routingResults); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("workload metadata granted elevation: %v", err)
	}
	if err := defaultLocalModelRouteAuthorizer(identity.WithElevatedUserAuthorization(hubClientContext), routingResults); err != nil {
		t.Fatalf("authorized user logging directive rejected: %v", err)
	}
}

func TestChatReceiverDistinguishesDownstreamFailure(test *testing.T) {
	originalConfig := configContext
	originalResolver := localModelRoutePromptResolver
	originalTranslator := localModelRouteTranslator
	originalAuthorizer := localModelRouteAuthorizer
	test.Cleanup(func() {
		configContext = originalConfig
		localModelRoutePromptResolver = originalResolver
		localModelRouteTranslator = originalTranslator
		localModelRouteAuthorizer = originalAuthorizer
	})
	var logs bytes.Buffer
	responses := make(chan *tccore.ChatMsg, 1)
	configContext = &tccore.ConfigContext{Log: log.New(&logs, "", 0), ChatSenderChan: &responses}
	localModelRoutePromptResolver = func(string) (string, bool) { return "{}", true }
	localModelRouteAuthorizer = func(context.Context, string) error { return nil }
	localModelRouteTranslator = func(string, string) (*LocalModelRouteExecution, error) {
		return nil, context.DeadlineExceeded
	}
	name, prompt, routingID, shutdown := "vico", "inspect worker", "routing-test", "SHUTDOWN"
	requests := make(chan *tccore.ChatMsg, 2)
	requests <- &tccore.ChatMsg{Name: &name, ChatId: &prompt, RoutingId: &routingID}
	requests <- &tccore.ChatMsg{Name: &shutdown}
	chatReceiver(requests)
	select {
	case response := <-responses:
		if response.Response == nil || *response.Response != "Vico routed diagnostic unavailable." {
			test.Fatalf("downstream failure was misreported: %#v", response)
		}
	default:
		test.Fatal("missing diagnostic failure response")
	}
	if !strings.Contains(logs.String(), "vico routed diagnostic request failed: context deadline exceeded") || strings.Contains(logs.String(), "vico local model request failed") {
		test.Fatalf("downstream failure was misclassified in logs: %s", logs.String())
	}
}

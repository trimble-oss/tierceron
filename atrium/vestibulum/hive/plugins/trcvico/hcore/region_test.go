package hcore

import (
	"context"
	"errors"
	"testing"
	"time"

	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-core/v2/core/pluginsync"
	trcshtalkcommon "github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcshtalk/ttcore/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRegionalBrokerFiltersHostsAndGlobalFanout(t *testing.T) {
	broker := newProxyRequestBroker()
	targets := map[string]struct{}{"rainier": {}}
	east := broker.beginHostPoll("east-0", "east", targets, "east")
	west := broker.beginHostPoll("west-0", "west", targets, "west")
	request := &proxyRequestEnvelope{targetPlugins: []string{"rainier"}, region: "east"}
	if deliveries := broker.enqueueFanout(request, false); deliveries != 1 || len(broker.deliveryQueues[east]) != 1 || len(broker.deliveryQueues[west]) != 0 {
		t.Fatal("regional request reached the wrong workload")
	}
	globalRequest := &proxyRequestEnvelope{targetPlugins: []string{"rainier"}}
	if deliveries := broker.enqueueFanout(globalRequest, false); deliveries != 2 || len(broker.deliveryQueues[west]) != 1 {
		t.Fatal("global request did not reach both regions")
	}
}

func TestRegionalLocalDispatchDoesNotSubstituteWrongRegion(t *testing.T) {
	previous := configContext
	configContext = &tccore.ConfigContext{Region: "east"}
	t.Cleanup(func() { configContext = previous })
	if localDiagnosticHandler(trcshtalkcommon.WithTargetRegion(context.Background(), "west"), []string{"rainier"}) != nil {
		t.Fatal("wrong-region local plugin was eligible")
	}
}

func TestRegionalLocalDispatchHonorsDeploymentDefaultRegion(t *testing.T) {
	previousConfig, previousNormalizer := configContext, localRegionNormalizer
	t.Cleanup(func() {
		configContext, localRegionNormalizer = previousConfig, previousNormalizer
		trcshtalkcommon.SetLocalDiagnosticHandler(nil)
	})
	const target = "regional-local-test"
	pluginsync.CreatePluginReadyChannel(target)
	trcshtalkcommon.SetLocalDiagnosticHandler(func(context.Context, string, string) (string, error) {
		return "local result", nil
	})
	SetLocalRegionNormalizer(func(region string) string {
		region = trcshtalkcommon.NormalizeRegion(region)
		if region == "" {
			return "west"
		}
		return region
	})
	for _, entry := range []struct {
		pod, query string
		eligible   bool
	}{
		{"", "west", true},
		{" ", "west", true},
		{"", "east", false},
		{" ", "east", false},
		{"east", "west", false},
		{"west", "east", false},
		{"east", "east", true},
		{"west", "west", true},
	} {
		configContext = &tccore.ConfigContext{Region: entry.pod}
		handler := localDiagnosticHandler(trcshtalkcommon.WithTargetRegion(context.Background(), entry.query), []string{target})
		if (handler != nil) != entry.eligible {
			t.Fatalf("pod region=%q query region=%q eligible=%t", entry.pod, entry.query, handler != nil)
		}
	}
}

func TestSamePodNamesInDifferentRegionsRemainDistinct(t *testing.T) {
	broker := newProxyRequestBroker()
	targets := map[string]struct{}{"rainier": {}}
	east := broker.beginHostPoll("rainier-0", "rainier", targets, "east")
	west := broker.beginHostPoll("rainier-0", "rainier", targets, "west")
	request := &proxyRequestEnvelope{targetPlugins: []string{"rainier"}, region: "east"}
	if east == west || broker.enqueueFanout(request, false) != 1 || len(broker.deliveryQueues[east]) != 1 || len(broker.deliveryQueues[west]) != 0 {
		t.Fatal("regional registration collided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	received, err := broker.dequeue(ctx, "rainier-0", "rainier", targets, "east")
	if err != nil || received != request {
		t.Fatalf("regional poll did not receive its request: %v", err)
	}
	if broker.enqueueFanout(&proxyRequestEnvelope{targetPlugins: []string{"rainier"}}, false) != 2 {
		t.Fatal("global request lost a same-named regional workload")
	}
}

func TestCompletedRequestRemovesOnlyItsPendingDeliveries(t *testing.T) {
	broker := newProxyRequestBroker()
	targets := map[string]struct{}{"worker": {}}
	host := broker.beginHostPoll("worker-0", "workers", targets, "region-a")
	first := &proxyRequestEnvelope{targetPlugins: []string{"worker"}, region: "region-a"}
	second := &proxyRequestEnvelope{targetPlugins: []string{"worker"}, region: "region-a"}
	broker.enqueueFanout(first, false)
	broker.enqueueFanout(second, false)
	broker.removeQueued(first)
	if len(broker.deliveryQueues[host]) != 1 || broker.deliveryQueues[host][0] != second {
		t.Fatal("cleanup removed or retained the wrong delivery")
	}
}

func TestCancelledPodRequestIsNotEnqueued(t *testing.T) {
	previous := proxyRequests
	proxyRequests = newProxyRequestBroker()
	t.Cleanup(func() { proxyRequests = previous })
	targets := map[string]struct{}{"worker": {}}
	host := proxyRequests.beginHostPoll("worker-0", "workers", targets, "region-a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := EnqueueProxyRequestToPod(ctx, "cancelled", "worker-0", []string{"worker"}, "request"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request returned %v", err)
	}
	if len(proxyRequests.deliveryQueues[host]) != 0 {
		t.Fatal("cancelled request was queued")
	}
}

func TestDuplicateInFlightMessageIDIsRejected(t *testing.T) {
	const id = "duplicate-in-flight"
	tracker := newProxyResponseTracker()
	proxyReplies.Store(id, tracker)
	t.Cleanup(func() { proxyReplies.CompareAndDelete(id, tracker) })
	if _, err := EnqueueProxyRequestReplies(context.Background(), id, []string{"worker"}, "request"); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate message ID returned %v", err)
	}
	if got, _ := proxyReplies.Load(id); got != tracker {
		t.Fatal("duplicate request replaced the original tracker")
	}
}

func TestDefaultLocalRegionDoesNotAssumeDeploymentRegions(t *testing.T) {
	previousConfig, previousNormalizer := configContext, localRegionNormalizer
	t.Cleanup(func() { configContext, localRegionNormalizer = previousConfig, previousNormalizer })
	configContext = &tccore.ConfigContext{}
	SetLocalRegionNormalizer(nil)
	if localRegionNormalizer(configContext.Region) != "" {
		t.Fatal("generic runtime assumed a default region")
	}
}

func TestDuplicateWorkloadReplyDoesNotCompleteGlobalFanout(t *testing.T) {
	tracker := newProxyResponseTracker()
	tracker.setExpected(2)
	if !tracker.addResponseFromSource("east/rainier/rainier-0", "east") || !tracker.addResponseFromSource("east/rainier/rainier-0", "east retry") {
		t.Fatal("workload reply retry was not acknowledged")
	}

	select {
	case <-tracker.complete:
		t.Fatal("duplicate reply replaced another region's result")
	default:
	}
	if !tracker.addResponseFromSource("west/rainier/rainier-0", "west") {
		t.Fatal("second region's reply was rejected")
	}
	select {
	case <-tracker.complete:
	default:
		t.Fatal("global request did not complete")
	}
	if responses := tracker.allResponses(); len(responses) != 2 || responses[0] != "east" || responses[1] != "west" {
		t.Fatalf("global replies=%v", responses)
	}
}

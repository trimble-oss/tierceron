module github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcvico

replace github.com/trimble-oss/tierceron-core/v2 => ../../../../../../tierceron-core

replace github.com/townsendmerino/goinfer => ./third_party/goinfer

replace github.com/townsendmerino/goinfer/cuda => ./third_party/goinfer/cuda

go 1.27.5

require (
	github.com/abadojack/whatlanggo v1.0.1
	github.com/townsendmerino/goinfer v0.22.0
	github.com/townsendmerino/goinfer/cuda v0.22.0
	github.com/trimble-oss/tierceron-core/v2 v2.13.1
	github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcshtalk v0.0.0-20260918175252-00c9428a705b
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v2 v2.4.0
)

require (
	github.com/ebitengine/purego v0.10.1 // indirect
	github.com/eitamring/gocudrv v0.3.2 // indirect
	github.com/glycerine/bchan v0.0.0-20170210221909-ad30cd867e1c // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/orcaman/concurrent-map/v2 v2.0.1 // indirect
	github.com/townsendmerino/aikit v1.57.0 // indirect
	github.com/townsendmerino/aikit/gpu v0.33.5 // indirect
	github.com/trimble-oss/tierceron-nute-core v1.0.11 // indirect
	golang.org/x/exp v0.0.0-20260410095643-746e56fc9e2f // indirect
	golang.org/x/net v0.60.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.42.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1 // indirect
)

replace github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcshtalk => ../trcshtalk

replace (
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp => go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.68.0
	go.opentelemetry.io/otel => go.opentelemetry.io/otel v1.43.0
	go.opentelemetry.io/otel/metric => go.opentelemetry.io/otel/metric v1.43.0
	go.opentelemetry.io/otel/sdk => go.opentelemetry.io/otel/sdk v1.43.0
	go.opentelemetry.io/otel/sdk/metric => go.opentelemetry.io/otel/sdk/metric v1.43.0
	go.opentelemetry.io/otel/trace => go.opentelemetry.io/otel/trace v1.43.0
)

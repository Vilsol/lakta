package temporal

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const (
	nativeClient = "client"
	nativeWorker = "worker"
)

func temporalKoanf(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"workflows": map[string]any{"temporal": map[string]any{config.DefaultInstanceName: values}}},
	}), nil))

	return k
}

func TestNative_ReachesClientAndWorkerOptions(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(temporalKoanf(t, map[string]any{
		"target": "temporal.example:7233",
		config.NativeKey: map[string]any{
			nativeClient: map[string]any{
				"identity": "orders-worker",
				"connection_options": map[string]any{
					"keep_alive_time": "45s",
					"tls":             map[string]any{"server_name": "temporal.example"},
				},
			},
			nativeWorker: map[string]any{
				"max_concurrent_activity_execution_size": 50,
				"worker_stop_timeout":                    "10s",
				"deployment_options":                     map[string]any{"version": map[string]any{"deployment_name": "orders"}},
			},
		},
	})))

	clientOpts := m.config.ClientOptions(nil, nil)
	testza.AssertEqual(t, "orders-worker", clientOpts.Identity)
	testza.AssertEqual(t, 45*time.Second, clientOpts.ConnectionOptions.KeepAliveTime)
	testza.AssertEqual(t, "temporal.example", clientOpts.ConnectionOptions.TLS.ServerName)
	// The module's own keys and what it sets in code are applied on top.
	testza.AssertEqual(t, "temporal.example:7233", clientOpts.HostPort)
	testza.AssertEqual(t, NewDefaultConfig().Namespace, clientOpts.Namespace)
	testza.AssertEqual(t, len(m.config.DialOptions()), len(clientOpts.ConnectionOptions.DialOptions))

	workerOpts := m.config.WorkerOptions(t.Context(), nil)
	testza.AssertEqual(t, 50, workerOpts.MaxConcurrentActivityExecutionSize)
	testza.AssertEqual(t, 10*time.Second, workerOpts.WorkerStopTimeout)
	testza.AssertEqual(t, "orders", workerOpts.DeploymentOptions.Version.DeploymentName)
	testza.AssertEqual(t, t.Context(), workerOpts.BackgroundActivityContext)

	// Without a native block the SDK's zero values are left for it to default.
	testza.AssertNil(t, NewModule().config.ClientOptions(nil, nil).ConnectionOptions.TLS)
	testza.AssertEqual(t, 0, NewModule().config.WorkerOptions(t.Context(), nil).MaxConcurrentActivityExecutionSize)
}

func TestNative_ReservedFieldsExistInSDKOptions(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	native := func(values map[string]any) error {
		return NewModule().LoadConfig(temporalKoanf(t, map[string]any{config.NativeKey: values}))
	}

	err := native(map[string]any{nativeWorker: map[string]any{"worker_stop_timout": "10s"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(),
		`key modules.workflows.temporal.default.native.worker.worker_stop_timout (did you mean "worker_stop_timeout"?)`)

	// A part that does not exist, and a field that is an interface.
	testza.AssertNotNil(t, native(map[string]any{"server": map[string]any{}}))
	testza.AssertNotNil(t, native(map[string]any{nativeClient: map[string]any{"logger": "x"}}))

	err = native(map[string]any{nativeClient: map[string]any{"host_port": "x:1"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.workflows.temporal.default.target")

	err = native(map[string]any{nativeClient: map[string]any{"namespace": "x"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.workflows.temporal.default.namespace")

	err = native(map[string]any{nativeWorker: map[string]any{"worker_stop_timeout": "later"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key modules.workflows.temporal.default.native.worker.worker_stop_timeout must be of type duration")
}

func TestValidate_RejectsTwoSourcesOfTransportSecurity(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(temporalKoanf(t, map[string]any{
		"task_queue": "billing",
		"insecure":   true,
		config.NativeKey: map[string]any{
			nativeClient: map[string]any{
				"connection_options": map[string]any{"tls": map[string]any{"server_name": "temporal.example"}},
			},
		},
	})))

	err := m.ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "both configure TLS")
}

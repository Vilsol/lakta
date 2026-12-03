package authgrpc_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/MarvinJWendt/testza"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func bearer(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
}

// A grpc.Server built by hand, outside any lakta module: the plain
// interceptors, and errgrpc rendering what they return.
func TestServerInterceptors_OnAPlainServer(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)
	public := authgrpc.WithPublic(func(procedure string) bool { return procedure == healthpb.Health_List_FullMethodName })

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(errgrpc.UnaryServerInterceptor(), authgrpc.UnaryServerInterceptor(reg, public)),
		grpc.ChainStreamInterceptor(errgrpc.StreamServerInterceptor(), authgrpc.StreamServerInterceptor(reg, public)),
	)
	healthpb.RegisterHealthServer(server, subjectHealthServer{})
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := healthpb.NewHealthClient(conn)

	for ctx, want := range map[context.Context]codes.Code{
		t.Context(): codes.Unauthenticated,
		bearer(t.Context(), signToken(t, []string{scopeRead}, nil)): codes.OK,
		bearer(t.Context(), signToken(t, []string{"write"}, nil)):   codes.PermissionDenied,
		bearer(t.Context(), "garbage.token.value"):                  codes.Unauthenticated,
	} {
		_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
		testza.AssertEqual(t, want, status.Code(err))

		stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
		testza.AssertNil(t, err)
		_, err = stream.Recv()
		testza.AssertEqual(t, want, status.Code(err))
	}

	// The public procedure gets past authentication without a token: the
	// server answers that it has no such handler, not that the caller is unknown.
	_, err = client.List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertEqual(t, codes.Unimplemented, status.Code(err))
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // test double
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The caller is told UNAUTHENTICATED and nothing else. Why the token was
// rejected is the cause of that AppError, which the error boundary logs with
// the failed call; nothing of the token itself is in it.
func TestRejection_ReasonReachesTheFailureLog(t *testing.T) {
	t.Parallel()
	const marker = "SECRET-CLAIM"

	server := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, subjectHealthServer{}),
		grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New()),
	)

	logs := &syncBuffer{}
	slice := testkit.NewSlice(t, server, verifier.NewModule()).WithConfig(verifierSettings())
	testkit.Mock(slice, slog.New(slog.NewJSONHandler(logs, nil))).Start()

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, server).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := healthpb.NewHealthClient(conn)

	unsigned, err := jwt.NewBuilder().Issuer("dev-cli").Subject(marker).Build()
	testza.AssertNoError(t, err)
	forged, err := jwt.Sign(unsigned, jwt.WithKey(jwa.HS256(), []byte("not-the-secret-not-the-secret-123")))
	testza.AssertNoError(t, err)

	// A well-formed header in front of claims jwx cannot decode: its error quotes the value.
	header, _, _ := strings.Cut(string(forged), ".")
	mistyped := header + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":"`+marker+`"}`)) + ".c2ln"

	tests := []struct {
		name   string
		token  string
		logged string
	}{
		{"missing", "", "token rejected: missing"},
		{"forged", string(forged), "token rejected: invalid: signature not verified"},
		{"mistyped", mistyped, "token rejected: malformed"},
	}

	for _, tt := range tests {
		ctx := t.Context()
		if tt.token != "" {
			ctx = bearer(ctx, tt.token)
		}

		_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
		testza.AssertEqual(t, codes.Unauthenticated, status.Code(err), tt.name)
		testza.AssertEqual(t, "authentication required", status.Convert(err).Message(), tt.name)

		var line string
		for l := range strings.Lines(logs.String()) {
			if strings.Contains(l, "grpc call failed") {
				line = l
			}
		}
		testza.AssertContains(t, line, `"cause":"`+tt.logged+`"`, tt.name)
	}

	for _, tt := range tests[1:] {
		testza.AssertFalse(t, strings.Contains(logs.String(), tt.token), tt.name)
	}
	testza.AssertFalse(t, strings.Contains(logs.String(), marker))
}

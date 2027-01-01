package remotos

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	catalogopb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/catalogo/v1"
	organizacionpb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/organizacion/v1"
)

type token struct{ err error }

func (f token) Token(context.Context) (string, error) { return "tk", f.err }

type pedido struct {
	ids  []string
	auth []string
}

type org struct {
	organizacionpb.UnimplementedOrganizacionServiceServer
	pedido pedido
}

func (s *org) SolicitarSnapshots(ctx context.Context, r *organizacionpb.SolicitarSnapshotsRequest) (*organizacionpb.SolicitarSnapshotsResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.pedido = pedido{r.GetTenantIds(), md.Get("authorization")}
	return &organizacionpb.SolicitarSnapshotsResponse{EventosEncolados: 1}, nil
}

type cat struct {
	catalogopb.UnimplementedCatalogoServiceServer
	pedido pedido
	espera time.Duration
}

func (s *cat) SolicitarSnapshots(ctx context.Context, r *catalogopb.SolicitarSnapshotsRequest) (*catalogopb.SolicitarSnapshotsResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.pedido = pedido{r.GetTenantIds(), md.Get("authorization")}
	select {
	case <-time.After(s.espera):
	case <-ctx.Done():
		// Un OK aquí podría llegar antes de que venza el plazo del cliente.
		return nil, ctx.Err()
	}
	return &catalogopb.SolicitarSnapshotsResponse{EventosEncolados: 4}, nil
}

func servir(t *testing.T, registrar func(*grpc.Server)) string {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	registrar(s)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

func TestSolicitarSnapshots(t *testing.T) {
	o, c := &org{}, &cat{}
	cfg := Config{Limite: 5 * time.Second,
		Organizacion: servir(t, func(s *grpc.Server) { organizacionpb.RegisterOrganizacionServiceServer(s, o) }),
		Catalogo:     servir(t, func(s *grpc.Server) { catalogopb.RegisterCatalogoServiceServer(s, c) }),
	}
	id := uuid.Must(uuid.NewV7())
	enc, err := SolicitarSnapshots(t.Context(), cfg, token{}, []uuid.UUID{id})
	if err != nil || enc != (Encolados{Organizacion: 1, Catalogo: 4}) {
		t.Fatalf("%+v, %v", enc, err)
	}
	for _, p := range []pedido{o.pedido, c.pedido} {
		if !slices.Equal(p.ids, []string{id.String()}) || !slices.Equal(p.auth, []string{"Bearer tk"}) {
			t.Errorf("pedido %+v", p)
		}
	}

	// Vacío significaría "todas": no se llega a pedir.
	o.pedido = pedido{}
	if _, err := SolicitarSnapshots(t.Context(), cfg, token{}, nil); err == nil || o.pedido.ids != nil {
		t.Errorf("sin empresas: err=%v, pedido %+v", err, o.pedido)
	}
	if _, err := SolicitarSnapshots(t.Context(), cfg, token{errors.New("sin token")}, []uuid.UUID{id}); err == nil {
		t.Error("sin token: se esperaba error")
	}
	// Un servicio que no responde no cuelga el comando.
	c.espera, cfg.Limite = time.Minute, 200*time.Millisecond
	if _, err := SolicitarSnapshots(t.Context(), cfg, token{}, []uuid.UUID{id}); status.Code(errors.Unwrap(err)) != codes.DeadlineExceeded {
		t.Errorf("límite: %v", err)
	}
}

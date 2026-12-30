// Package remotos llama por gRPC a los servicios que alimentan las réplicas,
// Organización (03) y Catálogo (04), con la cuenta svc-inventario.
package remotos

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sygns13/sisventas-v2-libs-go/auth"

	catalogopb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/catalogo/v1"
	organizacionpb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/organizacion/v1"
)

// Config de los destinos (prefijo SV).
type Config struct {
	Catalogo     string        `env:"CATALOGO_GRPC" required:"true"`     // host:puerto
	Organizacion string        `env:"ORGANIZACION_GRPC" required:"true"` // host:puerto
	Limite       time.Duration `env:"GRPC_LIMITE" default:"30s"`         // por llamada
}

// Encolados: eventos de snapshot que encoló cada servicio.
type Encolados struct{ Organizacion, Catalogo int32 }

// SolicitarSnapshots pide OrganizacionSnapshot y CatalogoSnapshot de esas
// empresas. Llegan por eventos a los consumidores; repetirlo no cambia el
// resultado.
func SolicitarSnapshots(ctx context.Context, cfg Config, f auth.FuenteToken, tenants []uuid.UUID, opts ...grpc.DialOption) (enc Encolados, err error) {
	if len(tenants) == 0 { // en el contrato, vacío = todos
		return enc, errors.New("remotos: falta al menos un tenant")
	}
	ids := make([]string, len(tenants))
	for i, t := range tenants {
		ids[i] = t.String()
	}
	org, err := conectar(cfg.Organizacion, f, opts)
	if err != nil {
		return enc, err
	}
	defer func() { _ = org.Close() }()
	cat, err := conectar(cfg.Catalogo, f, opts)
	if err != nil {
		return enc, err
	}
	defer func() { _ = cat.Close() }()

	octx, cancel := context.WithTimeout(ctx, cfg.Limite)
	defer cancel()
	ro, err := organizacionpb.NewOrganizacionServiceClient(org).SolicitarSnapshots(octx, &organizacionpb.SolicitarSnapshotsRequest{TenantIds: ids})
	if err != nil {
		return enc, fmt.Errorf("organizacion: %w", err)
	}
	enc.Organizacion = ro.GetEventosEncolados()

	cctx, cancel := context.WithTimeout(ctx, cfg.Limite)
	defer cancel()
	rc, err := catalogopb.NewCatalogoServiceClient(cat).SolicitarSnapshots(cctx, &catalogopb.SolicitarSnapshotsRequest{TenantIds: ids})
	if err != nil {
		return enc, fmt.Errorf("catalogo: %w", err)
	}
	enc.Catalogo = rc.GetEventosEncolados()
	return enc, nil
}

// conectar no abre la conexión todavía. Sin TLS: red interna de Docker, con el
// token de la cuenta de servicio en cada llamada (ADR-019 punto 4).
func conectar(destino string, f auth.FuenteToken, opts []grpc.DialOption) (*grpc.ClientConn, error) {
	return grpc.NewClient(destino, append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(auth.CredencialesRPC(f, true)),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	}, opts...)...)
}

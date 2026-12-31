// Package grpcapi expone el gRPC interno de Inventario (design §4.2;
// contratos/proto/sv/inventario/v1, stubs en pb/), solo a cuentas de servicio
// autorizadas (02 design §2; ADR-019). No pasa por Traefik: escucha en la red
// interna (sv-internal) sin TLS ni puerto publicado (ADR-019 punto 4).
package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sygns13/sisventas-v2-libs-go/auth"

	pb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/inventario/v1"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// Casos de uso que expone el gRPC (*aplicacion.Internas).
type Casos interface {
	ExistenciasYMovimientos(ctx context.Context, producto uuid.UUID) (aplicacion.ResumenProducto, error)
	Existencias(ctx context.Context, claves []aplicacion.ClaveExistencia) ([]dominio.Existencia, error)
	SolicitarSnapshots(ctx context.Context, tenants []uuid.UUID) (int, error)
}

// NuevoServidor crea el servidor gRPC con el interceptor de libs-go/auth (JWT
// obligatorio en el metadato authorization) y trazas y métricas OTel, y
// registra InventarioService.
func NuevoServidor(v auth.Verifier, c Casos, opts ...grpc.ServerOption) *grpc.Server {
	opts = append([]grpc.ServerOption{
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(auth.UnaryServerInterceptor(v)),
		grpc.ChainStreamInterceptor(auth.StreamServerInterceptor(v)),
	}, opts...)
	s := grpc.NewServer(opts...)
	pb.RegisterInventarioServiceServer(s, &servicio{c: c})
	return s
}

type servicio struct {
	pb.UnimplementedInventarioServiceServer
	c Casos
}

// autorizar: solo cuentas de servicio (un token de usuario nunca elige el
// tenant, IDN-R2) con los permisos de su azp (politica.yaml).
func autorizar(ctx context.Context, perms ...string) error {
	if p, ok := auth.FromContext(ctx); !ok || !p.Servicio {
		return status.Error(codes.PermissionDenied, "solo cuentas de servicio")
	}
	return auth.AutorizarGRPC(ctx, perms...)
}

// deTenant autoriza y fija el tenant de la petición.
func deTenant(ctx context.Context, tenantID, permiso string) (context.Context, error) {
	if err := autorizar(ctx, permiso); err != nil {
		return nil, err
	}
	tid, err := aUUID("tenant_id", tenantID)
	if err != nil {
		return nil, err
	}
	ctx, err = auth.ConTenantDeServicio(ctx, tid)
	if err != nil {
		return nil, auth.StatusGRPC(err)
	}
	return ctx, nil
}

func (s *servicio) ExistenciasYMovimientos(ctx context.Context, req *pb.ExistenciasYMovimientosRequest) (*pb.ExistenciasYMovimientosResponse, error) {
	ctx, err := deTenant(ctx, req.GetTenantId(), permisos.ProductoResumen)
	if err != nil {
		return nil, err
	}
	id, err := aUUID("producto_id", req.GetProductoId())
	if err != nil {
		return nil, err
	}
	p, err := s.c.ExistenciasYMovimientos(ctx, id)
	if err != nil {
		return nil, estado(ctx, err)
	}
	res := &pb.ExistenciasYMovimientosResponse{FisicoTotal: p.FisicoTotal.String(), TieneMovimientos: p.TieneMovimientos, TieneReservas: p.TieneReservas}
	for _, u := range p.Unidades {
		res.ProductoUnidadIdsConMovimientos = append(res.ProductoUnidadIdsConMovimientos, u.String())
	}
	return res, nil
}

func (s *servicio) ObtenerExistencias(ctx context.Context, req *pb.ObtenerExistenciasRequest) (*pb.ObtenerExistenciasResponse, error) {
	ctx, err := deTenant(ctx, req.GetTenantId(), permisos.Existencias)
	if err != nil {
		return nil, err
	}
	if n := len(req.GetClaves()); n < 1 || n > aplicacion.MaxClavesLote {
		return nil, status.Errorf(codes.InvalidArgument, "claves: de 1 a %d", aplicacion.MaxClavesLote)
	}
	claves := make([]aplicacion.ClaveExistencia, 0, len(req.GetClaves()))
	vistas := make(map[aplicacion.ClaveExistencia]bool, len(req.GetClaves()))
	for _, k := range req.GetClaves() {
		var c aplicacion.ClaveExistencia
		if c.ProductoID, err = aUUID("claves.producto_id", k.GetProductoId()); err != nil {
			return nil, err
		}
		if c.EstablecimientoID, err = aUUID("claves.establecimiento_id", k.GetEstablecimientoId()); err != nil {
			return nil, err
		}
		if !vistas[c] {
			vistas[c] = true
			claves = append(claves, c)
		}
	}
	es, err := s.c.Existencias(ctx, claves)
	if err != nil {
		return nil, estado(ctx, err)
	}
	res := &pb.ObtenerExistenciasResponse{Existencias: make([]*pb.Existencia, 0, len(es))}
	for _, e := range es {
		v := aplicacion.VistaExistencia(e)
		res.Existencias = append(res.Existencias, &pb.Existencia{
			ProductoId: v.ProductoID.String(), EstablecimientoId: v.EstablecimientoID.String(), Fisico: v.Fisico, Reservado: v.Reservado,
			Disponible: v.Disponible, Minimo: v.Minimo, Estado: estados[e.Estado()], CostoPromedio: v.CostoPromedio,
		})
	}
	return res, nil
}

var estados = map[dominio.EstadoStock]pb.EstadoStock{
	dominio.StockOK:      pb.EstadoStock_ESTADO_STOCK_OK,
	dominio.StockBajo:    pb.EstadoStock_ESTADO_STOCK_BAJO,
	dominio.StockAgotado: pb.EstadoStock_ESTADO_STOCK_AGOTADO,
}

func (s *servicio) SolicitarSnapshots(ctx context.Context, req *pb.SolicitarSnapshotsRequest) (*pb.SolicitarSnapshotsResponse, error) {
	perms := []string{permisos.Snapshots}
	if len(req.GetTenantIds()) == 0 {
		perms = append(perms, permisos.SnapshotsTodos)
	}
	if err := autorizar(ctx, perms...); err != nil {
		return nil, err
	}
	ids, err := aUUIDs("tenant_ids", req.GetTenantIds())
	if err != nil {
		return nil, err
	}
	n, err := s.c.SolicitarSnapshots(ctx, ids)
	if err != nil {
		return nil, estado(ctx, err)
	}
	return &pb.SolicitarSnapshotsResponse{EventosEncolados: int32(n)}, nil //nolint:gosec // G115: páginas << 2^31
}

func aUUID(campo, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, status.Error(codes.InvalidArgument, fmt.Sprintf("%s: debe ser un UUID", campo))
	}
	return id, nil
}

func aUUIDs(campo string, ss []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(ss))
	for _, s := range ss {
		id, err := aUUID(campo, s)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// estado traduce un error del caso de uso a un status de gRPC. Si el contexto
// terminó, manda su motivo: pgx y stream.Send lo envuelven de varias formas.
func estado(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, dominio.ErrNoEncontrado):
		return status.Error(codes.NotFound, "tenant no encontrado")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "plazo vencido")
	case errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
		return status.Error(codes.Canceled, "cancelado")
	}
	slog.ErrorContext(ctx, "error en el gRPC", slog.Any("error", err))
	return status.Error(codes.Internal, "error interno")
}

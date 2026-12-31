package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
)

func (t *txPG) EstadoInventario(ctx context.Context) (aplicacion.EstadoInventario, error) {
	e, err := t.q.EstadoInventario(ctx)
	if err == nil && aplicacion.EstadoInventario(e) == aplicacion.Inicializando {
		e, err = t.q.EstadoInventarioCompartido(ctx) // pudo cambiar mientras se esperaba
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return aplicacion.EstadoInventario(e), err
}

func (t *txPG) EstadoInventarioParaActualizar(ctx context.Context) (aplicacion.EstadoInventario, error) {
	e, err := t.q.EstadoInventarioParaActualizar(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return aplicacion.EstadoInventario(e.Estado), err
}

func (t *txPG) ActivarInventario(ctx context.Context) error {
	version, err := t.q.ActivarInventario(ctx)
	if err != nil {
		return err
	}
	return t.Publicar(ctx, aplicacion.EventoEstado(t.tenant, aplicacion.Activo, int(version)))
}

func (t *txPG) GuardarLineasConteo(ctx context.Context, establecimiento uuid.UUID, ls []aplicacion.Contado, en time.Time) error {
	b, err := json.Marshal(ls)
	if err != nil {
		return err
	}
	return t.q.GuardarLineasConteo(ctx, sqlc.GuardarLineasConteoParams{TenantID: t.tenant, EstablecimientoID: establecimiento, ContadoEn: en, Lineas: b})
}

func (t *txPG) CerrarConteoInicial(ctx context.Context, establecimiento uuid.UUID, actor string) (nuevo bool, err error) {
	n, err := t.q.CerrarConteoInicial(ctx, sqlc.CerrarConteoInicialParams{TenantID: t.tenant, EstablecimientoID: establecimiento, CerradoPor: oNulo(actor)})
	return n > 0, err
}

func (t *txPG) EstablecimientosActivosConteo(ctx context.Context) ([]aplicacion.EstablecimientoConteo, error) {
	fs, err := t.q.EstablecimientosActivosConteo(ctx)
	out := make([]aplicacion.EstablecimientoConteo, 0, len(fs))
	for _, f := range fs {
		out = append(out, aplicacion.EstablecimientoConteo(f))
	}
	return out, err
}

func (t *txPG) AvisosConteoInicial(ctx context.Context, establecimientos []uuid.UUID, maximo int32) (avisos []aplicacion.AvisoConteo, total int, err error) {
	fs, err := t.q.AvisosConteoInicial(ctx, sqlc.AvisosConteoInicialParams{Establecimientos: establecimientos, Maximo: maximo})
	for _, f := range fs {
		avisos, total = append(avisos, aviso(f.EstablecimientoID, f.ProductoID, f.SinContar)), int(f.Total)
	}
	return avisos, total, err
}

func aviso(establecimiento, producto uuid.UUID, sinContar bool) aplicacion.AvisoConteo {
	a := aplicacion.AvisoConteo{EstablecimientoID: establecimiento, ProductoID: producto, Motivo: aplicacion.MovidoTrasConteo}
	if sinContar {
		a.Motivo = aplicacion.SinContar
	}
	return a
}

func (t *txPG) StockDeVenta(ctx context.Context, venta uuid.UUID) (aplicacion.StockOmitido, error) {
	f, err := t.q.StockDeVenta(ctx, sqlc.StockDeVentaParams{Referencia: venta.String(), VentaID: venta})
	if errors.Is(err, pgx.ErrNoRows) {
		return aplicacion.StockOmitido{ReferenciaID: venta}, nil
	}
	return aplicacion.StockOmitido{ReferenciaID: venta, EstablecimientoID: f.EstablecimientoID, Productos: f.Productos}, err
}

func (t *txPG) OmitirEvento(ctx context.Context, e aplicacion.EventoRecibido, s aplicacion.StockOmitido) error {
	p := sqlc.OmitirEventoParams{EventID: e.ID, TenantID: t.tenant, Tipo: e.Tipo, ReferenciaID: aUUID(&s.ReferenciaID)}
	if len(s.Productos) > 0 {
		p.EstablecimientoID, p.Productos = aUUID(&s.EstablecimientoID), s.Productos
	}
	return t.q.OmitirEvento(ctx, p)
}

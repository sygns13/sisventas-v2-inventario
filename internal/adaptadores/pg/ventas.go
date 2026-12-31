package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

func (t *txPG) UltimaReserva(ctx context.Context, venta uuid.UUID) (*dominio.Reserva, error) {
	if err := t.q.BloquearVenta(ctx, venta.String()); err != nil {
		return nil, err
	}
	return t.reserva(ctx)(t.q.UltimaReservaParaActualizar(ctx, venta))
}

func (t *txPG) ReservaVencida(ctx context.Context, id uuid.UUID, hasta time.Time) (*dominio.Reserva, error) {
	return t.reserva(ctx)(t.q.ReservaVencidaParaActualizar(ctx, sqlc.ReservaVencidaParaActualizarParams{ID: id, Hasta: hasta}))
}

// reserva con sus líneas; nil si no hay fila.
func (t *txPG) reserva(ctx context.Context) func(sqlc.Reserva, error) (*dominio.Reserva, error) {
	return func(f sqlc.Reserva, err error) (*dominio.Reserva, error) {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ls, err := t.q.LineasDeReserva(ctx, f.ID)
		if err != nil {
			return nil, err
		}
		r := &dominio.Reserva{
			ID: f.ID, VentaID: f.VentaID, Estado: dominio.EstadoReserva(f.Estado), Motivo: dominio.MotivoLiberacion(f.MotivoLiberacion.String),
			ExpiraEn: f.ExpiraEn, CreadoEn: f.CreadoEn, Lineas: make([]dominio.LineaReserva, 0, len(ls)),
		}
		for _, l := range ls {
			ns, err := numerics(l.CantidadBase)
			if err != nil {
				return nil, err
			}
			r.Lineas = append(r.Lineas, dominio.LineaReserva{
				LineaID: l.LineaID, ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID, LoteID: deUUID(l.LoteID), Cantidad: ns[0],
			})
		}
		return r, nil
	}
}

func (t *txPG) InsertarReserva(ctx context.Context, r dominio.Reserva) error {
	if err := t.q.InsertarReserva(ctx, sqlc.InsertarReservaParams{
		ID: r.ID, TenantID: t.tenant, VentaID: r.VentaID, Estado: string(r.Estado), MotivoLiberacion: oNulo(string(r.Motivo)),
		ExpiraEn: r.ExpiraEn, CreadoEn: r.CreadoEn,
	}); err != nil || len(r.Lineas) == 0 {
		return err
	}
	fs := make([]filaLineaReserva, 0, len(r.Lineas))
	for _, l := range r.Lineas {
		fs = append(fs, filaLineaReserva{
			LineaID: l.LineaID, ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID, LoteID: l.LoteID, Cantidad: l.Cantidad.String(),
		})
	}
	b, err := json.Marshal(fs)
	if err != nil {
		return err
	}
	return t.q.InsertarLineasReserva(ctx, sqlc.InsertarLineasReservaParams{ReservaID: r.ID, TenantID: t.tenant, Lineas: b})
}

func (t *txPG) CerrarReserva(ctx context.Context, r dominio.Reserva) error {
	return filas(1, "reservas")(t.q.CerrarReserva(ctx, sqlc.CerrarReservaParams{
		ID: r.ID, Estado: string(r.Estado), MotivoLiberacion: oNulo(string(r.Motivo)),
	}))
}

func (t *txPG) DocumentosDeVenta(ctx context.Context, venta uuid.UUID) (map[dominio.TipoDocumento]dominio.Documento, error) {
	fs, err := t.q.DocumentosDeVenta(ctx, venta.String())
	out := make(map[dominio.TipoDocumento]dominio.Documento, len(fs))
	for _, f := range fs {
		out[dominio.TipoDocumento(f.Tipo)] = dominio.Documento{
			ID: f.ID, Tipo: dominio.TipoDocumento(f.Tipo), EstablecimientoID: f.EstablecimientoID, CreadoEn: f.CreadoEn,
			Referencia: &dominio.Referencia{Tipo: dominio.ReferenciaVenta, ID: venta.String(), Numero: f.ReferenciaNumero.String},
		}
	}
	return out, err
}

func (t *txPG) MovimientosDe(ctx context.Context, d dominio.Documento, tipo dominio.TipoMovimiento) ([]dominio.Movimiento, error) {
	fs, err := t.q.MovimientosDeDocumento(ctx, sqlc.MovimientosDeDocumentoParams{DocumentoID: d.ID, RegistradoEn: d.CreadoEn, Tipo: string(tipo)})
	if err != nil {
		return nil, err
	}
	out := make([]dominio.Movimiento, 0, len(fs))
	for _, f := range fs {
		ns, err := numerics(f.CantidadBase)
		if err != nil {
			return nil, err
		}
		m := dominio.Movimiento{Tipo: tipo, ProductoID: f.ProductoID, EstablecimientoID: d.EstablecimientoID, LoteID: deUUID(f.LoteID), Cantidad: ns[0]}
		if m.Costo, err = deNumeric(f.CostoUnitario); err != nil {
			return nil, err
		}
		if m.Origen, err = origen(f.UnidadOrigenID, f.CantidadOrigen, f.Factor); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func origen(unidad pgtype.UUID, cantidad, factor pgtype.Numeric) (*dominio.Origen, error) {
	id := deUUID(unidad)
	if id == nil {
		return nil, nil
	}
	ns, err := numerics(cantidad, factor)
	if err != nil {
		return nil, err
	}
	return &dominio.Origen{UnidadID: *id, Cantidad: ns[0], Factor: ns[1]}, nil
}

func (t *txPG) OmitirEvento(ctx context.Context, e aplicacion.EventoRecibido) error {
	return t.q.OmitirEvento(ctx, sqlc.OmitirEventoParams{EventID: e.ID, TenantID: t.tenant, Tipo: e.Tipo})
}

// ReservaVencida de una empresa.
type ReservaVencida struct{ TenantID, ID uuid.UUID }

// ReservasVencidas a esa hora, de todas las empresas, las más antiguas
// primero (función SECURITY DEFINER, 00003: solo ids).
func (r *Repositorio) ReservasVencidas(ctx context.Context, hasta time.Time, maximo int32) ([]ReservaVencida, error) {
	fs, err := sqlc.New(r.pool).ReservasVencidas(ctx, sqlc.ReservasVencidasParams{Hasta: hasta, Maximo: maximo})
	out := make([]ReservaVencida, 0, len(fs))
	for _, f := range fs {
		out = append(out, ReservaVencida(f))
	}
	return out, err
}

// ReservasVigentes cuenta las de todas las empresas (ídem).
func (r *Repositorio) ReservasVigentes(ctx context.Context) (int64, error) {
	return sqlc.New(r.pool).ReservasVigentes(ctx)
}

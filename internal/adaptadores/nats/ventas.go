package nats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/sygns13/sisventas-v2-libs-go/eventos"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

const (
	// StreamVentas de JetStream.
	StreamVentas = "VENTAS"
	// DurableVentas: un solo consumidor para la saga, así los eventos de una
	// venta se atienden en el orden en que se publicaron.
	DurableVentas = "inventario-ventas"
)

// Eventos de la saga de venta (09-ventas design §6).
const (
	TipoVentaPorConfirmar = "pe.sisventas.ventas.VentaPorConfirmar.v1"
	TipoVentaConfirmada   = "pe.sisventas.ventas.VentaConfirmada.v1"
	TipoVentaAnulada      = "pe.sisventas.ventas.VentaAnulada.v1"
)

// Métricas de design §7: inventario_reserva_duracion_seconds e
// inventario_descuadres_total (con alerta) en Prometheus.
var (
	medidor     = otel.Meter("github.com/sygns13/sisventas-v2-inventario/nats")
	mReserva, _ = medidor.Float64Histogram("inventario.reserva.duracion", metric.WithUnit("s"),
		metric.WithDescription("Procesar VentaPorConfirmar, sin el commit (INV-NF1)"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.02, 0.03, 0.05, 0.075, 0.1, 0.25, 0.5, 1, 2.5))
	mDescuadres, _ = medidor.Int64Counter("inventario.descuadres",
		metric.WithDescription("Ventas confirmadas sin stock suficiente (R605)"))
)

// ventaJSON: lo que Inventario usa de los tres eventos.
type ventaJSON struct {
	VentaID           uuid.UUID   `json:"ventaId"`
	EstablecimientoID uuid.UUID   `json:"establecimientoId"`
	Lineas            []lineaJSON `json:"lineas"`
	Comprobante       struct {
		Serie  string `json:"serie"`
		Numero int64  `json:"numero"`
	} `json:"comprobante"`
}

// lineaJSON: lo común a las líneas de una venta y de una compra.
type lineaJSON struct {
	LineaID      string    `json:"lineaId"`
	ProductoID   uuid.UUID `json:"productoId"`
	UnidadID     uuid.UUID `json:"unidadId"`
	Cantidad     string    `json:"cantidad"`
	Factor       string    `json:"factor"`
	CantidadBase string    `json:"cantidadBase"`
}

// linea valida la línea; vistas son las anteriores del mismo evento.
func (l lineaJSON) linea(vistas map[string]bool) (aplicacion.LineaEvento, error) {
	le := aplicacion.LineaEvento{ID: l.LineaID, ProductoID: l.ProductoID, UnidadID: l.UnidadID}
	if l.LineaID == "" || vistas[l.LineaID] {
		return le, fmt.Errorf("lineaId %q vacío o repetido", l.LineaID)
	}
	vistas[l.LineaID] = true
	if l.ProductoID == uuid.Nil || l.UnidadID == uuid.Nil {
		return le, fmt.Errorf("línea %s sin productoId o unidadId", l.LineaID)
	}
	for _, c := range []struct {
		campo, valor string
		destino      *dominio.Decimal
	}{{"cantidad", l.Cantidad, &le.Cantidad}, {"factor", l.Factor, &le.Factor}, {"cantidadBase", l.CantidadBase, &le.Base}} {
		d, err := dominio.ParseDecimal(c.valor)
		if err != nil || d == 0 {
			return le, fmt.Errorf("línea %s: %s %q", l.LineaID, c.campo, c.valor)
		}
		*c.destino = d
	}
	// INV-R1: Inventario no vuelve a convertir, pero tampoco acepta otra cuenta.
	if base, err := le.Cantidad.Por(le.Factor); err != nil || base != le.Base {
		return le, fmt.Errorf("línea %s: cantidadBase %s no es %s × %s", l.LineaID, l.CantidadBase, l.Cantidad, l.Factor)
	}
	return le, nil
}

func (j ventaJSON) venta() (aplicacion.Venta, error) {
	v := aplicacion.Venta{ID: j.VentaID, EstablecimientoID: j.EstablecimientoID, Lineas: make([]aplicacion.LineaEvento, 0, len(j.Lineas))}
	if j.EstablecimientoID == uuid.Nil || len(j.Lineas) == 0 {
		return v, errors.New("sin establecimientoId o lineas")
	}
	vistas := make(map[string]bool, len(j.Lineas))
	for _, l := range j.Lineas {
		le, err := l.linea(vistas)
		if err != nil {
			return v, err
		}
		v.Lineas = append(v.Lineas, le)
	}
	return v, nil
}

// Ventas atiende la saga de venta (H-INV-01, H-INV-02).
func Ventas(svc *aplicacion.Servicio) eventos.Handler {
	return func(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
		var j ventaJSON
		if err := decodificar(e, &j); err != nil {
			return err
		}
		if j.VentaID == uuid.Nil {
			return eventos.Permanente(fmt.Errorf("%s sin ventaId", e.Type))
		}
		recibido := aplicacion.EventoRecibido{ID: e.ID, Tipo: e.Type, Version: e.AggregateVersion}
		if e.Type == TipoVentaAnulada {
			return definitivo(pg.EnTxDeEvento(ctx, tx, e.TenantID, func(tx aplicacion.Tx) error {
				return svc.AnularVenta(ctx, tx, recibido, j.VentaID)
			}))
		}
		v, err := j.venta()
		if err != nil {
			return eventos.Permanente(fmt.Errorf("%s de la venta %s: %w", e.Type, j.VentaID, err))
		}
		switch e.Type {
		case TipoVentaPorConfirmar:
			inicio := time.Now()
			err := pg.EnTxDeEvento(ctx, tx, e.TenantID, func(tx aplicacion.Tx) error { return svc.ReservarVenta(ctx, tx, recibido, v) })
			mReserva.Record(ctx, time.Since(inicio).Seconds())
			return definitivo(err)
		case TipoVentaConfirmada:
			if j.Comprobante.Serie == "" || j.Comprobante.Numero < 1 {
				return eventos.Permanente(fmt.Errorf("%s de la venta %s sin comprobante", e.Type, v.ID))
			}
			v.Comprobante = fmt.Sprintf("%s-%08d", j.Comprobante.Serie, j.Comprobante.Numero)
			var descuadre bool
			err := pg.EnTxDeEvento(ctx, tx, e.TenantID, func(tx aplicacion.Tx) (err error) {
				descuadre, err = svc.ConfirmarVenta(ctx, tx, recibido, v)
				return err
			})
			if err == nil && descuadre { // si el commit falla, el evento vuelve: se cuenta una vez
				eventos.TrasCommit(ctx, func() {
					mDescuadres.Add(ctx, 1)
					slog.ErrorContext(ctx, "venta confirmada sin stock suficiente",
						slog.String("venta_id", v.ID.String()), slog.String("comprobante", v.Comprobante))
				})
			}
			return definitivo(err)
		}
		return eventos.Permanente(fmt.Errorf("tipo inesperado %s", e.Type))
	}
}

// definitivo: un dato que las reglas rechazan no mejora con reintentos.
func definitivo(err error) error {
	if _, ok := errors.AsType[*dominio.ErrValidacion](err); ok || errors.Is(err, dominio.ErrRango) {
		return eventos.Permanente(err)
	}
	return err
}

// ConsumirVentas atiende la saga hasta que ctx termine (ver ConsumirCatalogo).
func ConsumirVentas(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool, svc *aplicacion.Servicio) error {
	mDescuadres.Add(ctx, 0) // la serie existe desde el inicio: el primero ya es un aumento (R101)
	return consumir(ctx, js, pool, StreamVentas, DurableVentas, Ventas(svc), TipoVentaPorConfirmar, TipoVentaConfirmada, TipoVentaAnulada)
}

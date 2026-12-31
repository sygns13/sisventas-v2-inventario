package nats

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sygns13/sisventas-v2-libs-go/eventos"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

const (
	// StreamCompras de JetStream.
	StreamCompras = "COMPRAS"
	// DurableCompras: uno solo, así la reversión de una compra se atiende
	// después de su ingreso.
	DurableCompras = "inventario-compras"
)

// Eventos de la recepción de una compra (08-compras design §4).
const (
	TipoIngresoRegistrado = "pe.sisventas.compras.IngresoMercaderiaRegistrado.v1"
	TipoIngresoRevertido  = "pe.sisventas.compras.IngresoMercaderiaRevertido.v1"
)

// compraJSON: lo que Inventario usa de los dos eventos.
type compraJSON struct {
	CompraID          uuid.UUID         `json:"compraId"`
	RecepcionID       uuid.UUID         `json:"recepcionId"`
	EstablecimientoID uuid.UUID         `json:"establecimientoId"`
	Lineas            []lineaCompraJSON `json:"lineas"`
}

type lineaCompraJSON struct {
	lineaJSON
	Costo string `json:"costoUnitarioSinIgv"`
	Lote  *struct {
		Codigo      string  `json:"codigo"`
		Vencimiento *string `json:"vencimiento"`
	} `json:"lote"`
}

func (j compraJSON) compra() (aplicacion.Compra, error) {
	c := aplicacion.Compra{ID: j.CompraID, RecepcionID: j.RecepcionID, EstablecimientoID: j.EstablecimientoID, Lineas: make([]aplicacion.LineaCompra, 0, len(j.Lineas))}
	if j.CompraID == uuid.Nil || j.RecepcionID == uuid.Nil || j.EstablecimientoID == uuid.Nil || len(j.Lineas) == 0 {
		return c, errors.New("sin compraId, recepcionId, establecimientoId o lineas")
	}
	vistas := make(map[string]bool, len(j.Lineas))
	for _, l := range j.Lineas {
		base, err := l.linea(vistas)
		if err != nil {
			return c, err
		}
		lc := aplicacion.LineaCompra{LineaEvento: base}
		if lc.Costo, err = dominio.ParseDecimal(l.Costo); err != nil {
			return c, fmt.Errorf("línea %s: costoUnitarioSinIgv %q", l.LineaID, l.Costo)
		}
		if l.Lote != nil {
			lc.Lote = &dominio.DatosLote{Codigo: l.Lote.Codigo, FechaVencimiento: l.Lote.Vencimiento}
		}
		c.Lineas = append(c.Lineas, lc)
	}
	return c, nil
}

// Compras atiende la recepción de una compra y su reversión (H-INV-03).
func Compras(svc *aplicacion.Servicio) eventos.Handler {
	return func(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
		var j compraJSON
		if err := decodificar(e, &j); err != nil {
			return err
		}
		c, err := j.compra()
		if err != nil {
			return eventos.Permanente(fmt.Errorf("%s de la compra %s: %w", e.Type, j.CompraID, err))
		}
		aplicar := svc.IngresarCompra
		switch e.Type {
		case TipoIngresoRegistrado:
		case TipoIngresoRevertido:
			aplicar = svc.RevertirCompra
		default:
			return eventos.Permanente(fmt.Errorf("tipo inesperado %s", e.Type))
		}
		return definitivo(pg.EnTxDeEvento(ctx, tx, e.TenantID, func(tx aplicacion.Tx) error {
			return aplicar(ctx, tx, aplicacion.EventoRecibido{ID: e.ID, Tipo: e.Type, Version: e.AggregateVersion}, c)
		}))
	}
}

// ConsumirCompras atiende las compras hasta que ctx termine (ver ConsumirCatalogo).
func ConsumirCompras(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool, svc *aplicacion.Servicio) error {
	return consumir(ctx, js, pool, StreamCompras, DurableCompras, Compras(svc), TipoIngresoRegistrado, TipoIngresoRevertido)
}

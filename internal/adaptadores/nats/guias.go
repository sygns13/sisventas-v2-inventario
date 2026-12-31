package nats

import (
	"context"
	"fmt"
	"regexp"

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
	// StreamFacturacion de JetStream.
	StreamFacturacion = "FACTURACION"
	// DurableFacturacion: los demás eventos de Facturación no se consumen.
	DurableFacturacion = "inventario-facturacion"
)

// Eventos de la guía de remisión (11-facturacion-sunat design §4.3).
const (
	TipoGuiaEmitida        = "pe.sisventas.facturacion.GuiaRemisionEmitida.v1"
	TipoGuiaEstadoCambiado = "pe.sisventas.facturacion.GuiaRemisionEstadoCambiado.v1"
)

// Orígenes de una guía: la de una venta la sigue Ventas (09).
const (
	origenTransferencia = "TRANSFERENCIA"
	origenVenta         = "VENTA"
)

// maxNumeroGuia: 8 dígitos.
const maxNumeroGuia = 99_999_999

var reSerieGuia = regexp.MustCompile(`^T[0-9A-Z]{3}$`)

type guiaJSON struct {
	GuiaID     uuid.UUID `json:"guiaId"`
	OrigenTipo string    `json:"origenTipo"`
	OrigenID   uuid.UUID `json:"origenId"`
	Serie      string    `json:"serie"`
	Numero     int       `json:"numero"`
	Estado     string    `json:"estado"`
}

// Guias refleja en la transferencia el número y el estado de su guía de
// remisión (H-INV-06).
func Guias(svc *aplicacion.Servicio) eventos.Handler {
	return func(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
		if e.Type != TipoGuiaEmitida && e.Type != TipoGuiaEstadoCambiado {
			return eventos.Permanente(fmt.Errorf("tipo inesperado %s", e.Type))
		}
		var j guiaJSON
		if err := decodificar(e, &j); err != nil {
			return err
		}
		switch j.OrigenTipo {
		case origenTransferencia:
		case origenVenta:
			return nil
		default:
			return eventos.Permanente(fmt.Errorf("%s con origenTipo %q", e.Type, j.OrigenTipo))
		}
		estado, ok := dominio.EstadoDeGuia(j.Estado)
		if !ok || j.GuiaID == uuid.Nil || j.OrigenID == uuid.Nil || !reSerieGuia.MatchString(j.Serie) || j.Numero < 1 || j.Numero > maxNumeroGuia || e.AggregateVersion < 1 {
			return eventos.Permanente(fmt.Errorf("%s de la guía %s: guiaId, origenId, serie %q, numero %d, estado %q o versión %d inválidos",
				e.Type, j.GuiaID, j.Serie, j.Numero, j.Estado, e.AggregateVersion))
		}
		return definitivo(pg.EnTxDeEvento(ctx, tx, e.TenantID, func(tx aplicacion.Tx) error {
			return svc.ActualizarGuia(ctx, tx, aplicacion.GuiaEmitida{
				ID: j.GuiaID, TransferenciaID: j.OrigenID, Serie: j.Serie, Numero: j.Numero, Estado: estado, Version: e.AggregateVersion,
			})
		}))
	}
}

// ConsumirFacturacion atiende las guías hasta que ctx termine (ver ConsumirCatalogo).
func ConsumirFacturacion(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool, svc *aplicacion.Servicio) error {
	return consumir(ctx, js, pool, StreamFacturacion, DurableFacturacion, Guias(svc), TipoGuiaEmitida, TipoGuiaEstadoCambiado)
}

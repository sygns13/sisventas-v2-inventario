package dominio

import (
	"time"

	"github.com/google/uuid"
)

// EstadoReserva de una venta (ADR-011).
type EstadoReserva string

// Estados de una reserva.
const (
	ReservaVigente   EstadoReserva = "VIGENTE"
	ReservaConsumida EstadoReserva = "CONSUMIDA"
	ReservaLiberada  EstadoReserva = "LIBERADA"
)

// MotivoLiberacion de una reserva LIBERADA.
type MotivoLiberacion string

// Motivos de liberación.
const (
	Expirada MotivoLiberacion = "EXPIRADA"
	Anulada  MotivoLiberacion = "ANULADA"
)

// Reserva de stock de una venta: una por intento (R607). La última es el
// estado de la venta en Inventario: CONSUMIDA = ya se descontó, con reserva o
// sin ella; LIBERADA por ANULADA = ya no se reserva ni se descuenta.
type Reserva struct {
	ID, VentaID        uuid.UUID
	Estado             EstadoReserva
	Motivo             MotivoLiberacion // solo LIBERADA
	ExpiraEn, CreadoEn time.Time
	Lineas             []LineaReserva
}

// LineaReserva: lo que una línea de la venta toma de un lote (nil = el
// producto no los controla).
type LineaReserva struct {
	LineaID                       string
	ProductoID, EstablecimientoID uuid.UUID
	LoteID                        *uuid.UUID
	Cantidad                      Decimal
}

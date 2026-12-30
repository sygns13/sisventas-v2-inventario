package dominio

import (
	"time"

	"github.com/google/uuid"
)

// Producto (réplica de Catálogo) con sus unidades.
type Producto struct {
	ID            uuid.UUID
	ControlaLotes bool
	Minimo        *Decimal
	Unidades      []Unidad
}

// Unidad de un producto (ProductoUnidad de Catálogo).
type Unidad struct {
	ID          uuid.UUID
	Abreviatura string
	Factor      Decimal // unidades base que contiene
	EsBase      bool
}

// Base: la unidad base del producto.
func (p Producto) Base() Unidad {
	for _, u := range p.Unidades {
		if u.EsBase {
			return u
		}
	}
	return Unidad{Factor: unidad}
}

// Unidad busca una unidad del producto.
func (p Producto) Unidad(id uuid.UUID) (Unidad, bool) {
	for _, u := range p.Unidades {
		if u.ID == id {
			return u, true
		}
	}
	return Unidad{}, false
}

// Origen: unidad y cantidad con que se registró un movimiento.
type Origen struct {
	UnidadID         uuid.UUID
	Cantidad, Factor Decimal
}

// Parcial: la porción del origen que corresponde a base unidades base (una
// salida repartida entre lotes). Nunca 0, aunque el redondeo lo diera.
func (o Origen) Parcial(base Decimal) (Origen, error) {
	c, err := base.Entre(o.Factor)
	o.Cantidad = max(c, 1)
	return o, err
}

// Movimiento: línea del kardex (INV-R3).
type Movimiento struct {
	ID                            uuid.UUID
	Tipo                          TipoDocumento
	ProductoID, EstablecimientoID uuid.UUID
	LoteID                        *uuid.UUID
	Cantidad                      Decimal // con signo
	Saldo                         Decimal // físico de la existencia después
	Costo, PromedioResultante     *Decimal
	Origen                        *Origen // nil = en unidad base
	FechaNegocio                  Fecha
	RegistradoEn                  time.Time
}

// Documento de movimiento.
type Documento struct {
	ID                uuid.UUID
	Tipo              TipoDocumento
	EstablecimientoID uuid.UUID
	MotivoCodigo      string
	Motivo            *string
	EsConteoInicial   bool
	CreadoPor         string
	CreadoEn          time.Time
	Movimientos       []Movimiento
}

package dominio

import (
	"time"

	"github.com/google/uuid"
)

// Producto (réplica de Catálogo) con sus unidades.
type Producto struct {
	ID             uuid.UUID
	Codigo, Nombre string
	ControlaLotes  bool
	Minimo         *Decimal
	Unidades       []Unidad
}

// Unidad de un producto (ProductoUnidad de Catálogo).
type Unidad struct {
	ID          uuid.UUID
	Abreviatura string
	CodigoSunat string  // catálogo SUNAT 03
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

// TipoMovimiento del kardex. En los documentos que registra un usuario es el
// tipo del documento.
type TipoMovimiento string

// Movimientos de una venta.
const (
	SalidaVenta    TipoMovimiento = "SALIDA_VENTA"
	ReversionVenta TipoMovimiento = "REVERSION_VENTA"
	// FaltanteVenta: lo vendido que no había. No mueve el físico: su saldo es el
	// que quedó y no se suma con los demás movimientos (R608).
	FaltanteVenta TipoMovimiento = "FALTANTE_VENTA"
)

// Movimientos de una transferencia: uno en cada establecimiento.
const (
	TransferenciaSalida  TipoMovimiento = "TRANSFERENCIA_SALIDA"
	TransferenciaIngreso TipoMovimiento = "TRANSFERENCIA_INGRESO"
)

// Movimientos de una compra.
const (
	IngresoCompra   TipoMovimiento = "INGRESO_COMPRA"
	ReversionCompra TipoMovimiento = "REVERSION_COMPRA"
)

// Referencia.Tipo de los documentos de una venta o de una compra.
const (
	ReferenciaVenta  = "VENTA"
	ReferenciaCompra = "COMPRA"
)

// Referencia de lo que originó un documento.
type Referencia struct {
	Tipo, ID string
	Numero   string // visible: el comprobante, F001-00000412; vacío = sin número
	// RecepcionID: solo en una compra, que se puede recibir más de una vez.
	RecepcionID *uuid.UUID
}

// Movimiento: línea del kardex (INV-R3).
type Movimiento struct {
	ID                            uuid.UUID
	Tipo                          TipoMovimiento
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
	DestinoID         *uuid.UUID // solo en una transferencia
	Guia              *Guia      // nil = sin guía de remisión
	MotivoCodigo      string
	Motivo            *string
	Referencia        *Referencia
	EsConteoInicial   bool
	CreadoPor         string // vacío = lo originó un evento
	CreadoEn          time.Time
	Movimientos       []Movimiento
}

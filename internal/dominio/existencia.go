package dominio

import "github.com/google/uuid"

// EstadoStock de una existencia (H-INV-08).
type EstadoStock string

// Estados de stock.
const (
	StockOK      EstadoStock = "OK"
	StockBajo    EstadoStock = "BAJO"
	StockAgotado EstadoStock = "AGOTADO"
)

// Existencia de un producto en un establecimiento, en unidad base (INV-R1).
type Existencia struct {
	ProductoID, EstablecimientoID uuid.UUID
	Fisico, Reservado             Decimal
	CostoPromedio                 *Decimal // nil = sin costo conocido
	Minimo                        *Decimal // de Catálogo; nil = sin mínimo
	Version                       int64
}

// Disponible = físico − reservado (INV-R2).
func (e Existencia) Disponible() Decimal { return e.Fisico - e.Reservado }

// Estado: AGOTADO con disponible 0, BAJO si no supera el mínimo, OK si no.
func (e Existencia) Estado() EstadoStock {
	switch d := e.Disponible(); {
	case d <= 0:
		return StockAgotado
	case e.Minimo != nil && d <= *e.Minimo:
		return StockBajo
	}
	return StockOK
}

// CruzoMinimo: de OK a BAJO, o directo a AGOTADO, en un producto con mínimo
// (R601). Subir nunca avisa.
func CruzoMinimo(antes, despues Existencia) bool {
	return despues.Minimo != nil && antes.Estado() == StockOK && despues.Estado() != StockOK
}

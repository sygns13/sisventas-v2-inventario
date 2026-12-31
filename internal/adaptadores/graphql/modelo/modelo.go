// Package modelo tiene las entidades federadas, los tipos del subgrafo que
// envuelven a los de dominio y los escalares propios (gqlgen.yml).
package modelo

import (
	"fmt"
	"strconv"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Producto: entidad de Catálogo; aquí, sus existencias.
type Producto struct{ ID uuid.UUID }

// IsEntity la marca como entidad federada.
func (Producto) IsEntity() {}

// Establecimiento: entidad de Organización.
type Establecimiento struct{ ID uuid.UUID }

// IsEntity la marca como entidad federada.
func (Establecimiento) IsEntity() {}

// ProductoUnidad: entidad de Catálogo.
type ProductoUnidad struct{ ID uuid.UUID }

// IsEntity la marca como entidad federada.
func (ProductoUnidad) IsEntity() {}

// StockEstablecimiento: entidad que resuelve la suscripción stockActualizado.
type StockEstablecimiento struct{ EstablecimientoID uuid.UUID }

// IsEntity la marca como entidad federada.
func (StockEstablecimiento) IsEntity() {}

// Establecimiento de Organización.
func (s StockEstablecimiento) Establecimiento() *Establecimiento {
	return &Establecimiento{s.EstablecimientoID}
}

// Existencias de un producto en un establecimiento.
type Existencias struct{ dominio.Existencia }

// Producto de Catálogo.
func (e Existencias) Producto() *Producto { return &Producto{e.ProductoID} }

// Establecimiento de Organización.
func (e Existencias) Establecimiento() *Establecimiento { return &Establecimiento{e.EstablecimientoID} }

// FisicoBase en unidad base.
func (e Existencias) FisicoBase() dominio.Decimal { return e.Fisico }

// ReservadoBase en unidad base.
func (e Existencias) ReservadoBase() dominio.Decimal { return e.Reservado }

// DisponibleBase en unidad base.
func (e Existencias) DisponibleBase() dominio.Decimal { return e.Disponible() }

// Lote de un producto en un establecimiento.
type Lote struct{ dominio.Lote }

// Producto de Catálogo.
func (l Lote) Producto() *Producto { return &Producto{l.ProductoID} }

// Establecimiento de Organización.
func (l Lote) Establecimiento() *Establecimiento { return &Establecimiento{l.EstablecimientoID} }

// FisicoBase en unidad base.
func (l Lote) FisicoBase() dominio.Decimal { return l.Fisico }

// ReservadoBase en unidad base.
func (l Lote) ReservadoBase() dominio.Decimal { return l.Reservado }

// Movimiento del kardex.
type Movimiento struct{ aplicacion.MovimientoKardex }

// Producto de Catálogo.
func (m Movimiento) Producto() *Producto { return &Producto{m.ProductoID} }

// Establecimiento de Organización.
func (m Movimiento) Establecimiento() *Establecimiento { return &Establecimiento{m.EstablecimientoID} }

// CantidadBase con signo.
func (m Movimiento) CantidadBase() dominio.Decimal { return m.Cantidad }

// SaldoBase: físico después del movimiento.
func (m Movimiento) SaldoBase() dominio.Decimal { return m.Saldo }

// UnidadOrigen con que se registró; nil = en unidad base.
func (m Movimiento) UnidadOrigen() *ProductoUnidad {
	if m.Origen == nil {
		return nil
	}
	return &ProductoUnidad{m.Origen.UnidadID}
}

// CantidadOrigen en UnidadOrigen.
func (m Movimiento) CantidadOrigen() *dominio.Decimal {
	if m.Origen == nil {
		return nil
	}
	return &m.Origen.Cantidad
}

// Referencia de lo que originó un documento.
type Referencia struct {
	Tipo, Valor string
	Numero      *string
}

// Documento de movimiento, sin sus movimientos.
type Documento struct{ dominio.Documento }

// Establecimiento de Organización.
func (d Documento) Establecimiento() *Establecimiento { return &Establecimiento{d.EstablecimientoID} }

// EstablecimientoDestino: solo en una transferencia.
func (d Documento) EstablecimientoDestino() *Establecimiento {
	if d.DestinoID == nil {
		return nil
	}
	return &Establecimiento{*d.DestinoID}
}

// MotivoCodigo; nil si el documento no lleva.
func (d Documento) MotivoCodigo() *string { return opcional(d.Documento.MotivoCodigo) }

// Referencia: la venta o la compra que lo originó.
func (d Documento) Referencia() *Referencia {
	r := d.Documento.Referencia
	if r == nil {
		return nil
	}
	return &Referencia{Tipo: r.Tipo, Valor: r.ID, Numero: opcional(r.Numero)}
}

// Guia de remisión de una transferencia.
type Guia struct {
	GuiaID        *uuid.UUID
	Estado        dominio.EstadoGuia
	Serie, Numero *string
}

// Transferencia: su documento, sin los movimientos.
type Transferencia struct{ dominio.Documento }

// Origen de la transferencia.
func (t Transferencia) Origen() *Establecimiento { return &Establecimiento{t.EstablecimientoID} }

// Destino de la transferencia.
func (t Transferencia) Destino() *Establecimiento { return &Establecimiento{*t.DestinoID} }

// Guia; nil = sin guía.
func (t Transferencia) Guia() *Guia {
	g := t.Documento.Guia
	if g == nil {
		return nil
	}
	v := &Guia{GuiaID: g.ID, Estado: g.Estado, Serie: opcional(g.Serie)}
	if g.Numero > 0 {
		v.Numero = new(strconv.Itoa(g.Numero))
	}
	return v
}

func opcional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// MarshalDecimal escribe Decimal como texto, sin pasar por float (ADR-013).
func MarshalDecimal(d dominio.Decimal) graphql.Marshaler { return graphql.MarshalString(d.String()) }

// UnmarshalDecimal lee el texto del contrato.
func UnmarshalDecimal(v any) (dominio.Decimal, error) {
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("se esperaba un texto para Decimal, no %T", v)
	}
	return dominio.ParseDecimal(s)
}

// MarshalDate escribe la fecha de negocio (AAAA-MM-DD).
func MarshalDate(f dominio.Fecha) graphql.Marshaler { return graphql.MarshalString(string(f)) }

// UnmarshalDate la lee.
func UnmarshalDate(v any) (dominio.Fecha, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("se esperaba un texto para Date, no %T", v)
	}
	f, err := dominio.ParseFecha(s)
	if err != nil {
		return "", dominio.Validacion("fecha", "No es una fecha válida (AAAA-MM-DD).")
	}
	return f, nil
}

// MarshalDateTime escribe el instante en UTC, con milisegundos.
func MarshalDateTime(t time.Time) graphql.Marshaler {
	return graphql.MarshalString(t.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
}

// UnmarshalDateTime lo lee. Ningún argumento lo usa hoy.
func UnmarshalDateTime(v any) (time.Time, error) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, fmt.Errorf("se esperaba un texto para DateTime, no %T", v)
	}
	return time.Parse(time.RFC3339Nano, s)
}

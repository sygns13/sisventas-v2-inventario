package aplicacion

import (
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Tipos de los eventos que publica Inventario (07-inventario design §5).
const (
	TipoMovimientoRegistrado = "pe.sisventas.inventario.MovimientoInventarioRegistrado.v1"
	TipoStockActualizado     = "pe.sisventas.inventario.StockActualizado.v1"
	TipoStockBajoMinimo      = "pe.sisventas.inventario.StockBajoMinimo.v1"
	TipoLoteActualizado      = "pe.sisventas.inventario.LoteActualizado.v1"
)

// DocumentoVista = DocumentoMovimiento de _tipos/inventario.
type DocumentoVista struct {
	ID                       uuid.UUID         `json:"id"`
	Tipo                     string            `json:"tipo"`
	EstablecimientoID        uuid.UUID         `json:"establecimientoId"`
	EstablecimientoDestinoID *uuid.UUID        `json:"establecimientoDestinoId"`
	MotivoCodigo             string            `json:"motivoCodigo"`
	Motivo                   *string           `json:"motivo"`
	Referencia               *struct{}         `json:"referencia"` // venta o compra: T4 y T5
	EsConteoInicial          bool              `json:"esConteoInicial"`
	CreadoPor                string            `json:"creadoPor"`
	CreadoEn                 time.Time         `json:"creadoEn"`
	Movimientos              []MovimientoVista `json:"movimientos"`
}

// MovimientoVista = Movimiento de _tipos/inventario.
type MovimientoVista struct {
	ID                      uuid.UUID    `json:"id"`
	Tipo                    string       `json:"tipo"`
	ProductoID              uuid.UUID    `json:"productoId"`
	EstablecimientoID       uuid.UUID    `json:"establecimientoId"`
	LoteID                  *uuid.UUID   `json:"loteId"`
	CantidadBase            string       `json:"cantidadBase"`
	SaldoBase               string       `json:"saldoBase"`
	CostoUnitario           *string      `json:"costoUnitario"`
	CostoPromedioResultante *string      `json:"costoPromedioResultante"`
	Origen                  *OrigenVista `json:"origen"`
	FechaNegocio            string       `json:"fechaNegocio"`
	RegistradoEn            time.Time    `json:"registradoEn"`
}

// OrigenVista: unidad y cantidad con que se registró.
type OrigenVista struct {
	ProductoUnidadID uuid.UUID `json:"productoUnidadId"`
	Cantidad         string    `json:"cantidad"`
	Factor           string    `json:"factor"`
}

// ExistenciaVista = Existencia de _tipos/inventario.
type ExistenciaVista struct {
	ProductoID        uuid.UUID `json:"productoId"`
	EstablecimientoID uuid.UUID `json:"establecimientoId"`
	Fisico            string    `json:"fisico"`
	Reservado         string    `json:"reservado"`
	Disponible        string    `json:"disponible"`
	Minimo            *string   `json:"minimo"`
	Estado            string    `json:"estado"`
	CostoPromedio     *string   `json:"costoPromedio"`
	Version           int64     `json:"version"`
}

// LoteVista = Lote del contrato REST y de _tipos/inventario.
type LoteVista struct {
	ID                uuid.UUID      `json:"id"`
	ProductoID        uuid.UUID      `json:"productoId"`
	EstablecimientoID uuid.UUID      `json:"establecimientoId"`
	Codigo            string         `json:"codigo"`
	FechaIngreso      dominio.Fecha  `json:"fechaIngreso"`
	FechaVencimiento  *dominio.Fecha `json:"fechaVencimiento"`
	Fisico            string         `json:"fisico"`
	Reservado         string         `json:"reservado"`
	Orden             int            `json:"orden"`
	Activo            bool           `json:"activo"`
	Version           int            `json:"version"`
}

func texto(d *dominio.Decimal) *string {
	if d == nil {
		return nil
	}
	return new(d.String())
}

// VistaDocumento para el evento.
func VistaDocumento(d dominio.Documento) DocumentoVista {
	v := DocumentoVista{
		ID: d.ID, Tipo: string(d.Tipo), EstablecimientoID: d.EstablecimientoID, MotivoCodigo: d.MotivoCodigo, Motivo: d.Motivo,
		EsConteoInicial: d.EsConteoInicial, CreadoPor: d.CreadoPor, CreadoEn: d.CreadoEn,
		Movimientos: make([]MovimientoVista, 0, len(d.Movimientos)),
	}
	for _, m := range d.Movimientos {
		mv := MovimientoVista{
			ID: m.ID, Tipo: string(m.Tipo), ProductoID: m.ProductoID, EstablecimientoID: m.EstablecimientoID, LoteID: m.LoteID,
			CantidadBase: m.Cantidad.String(), SaldoBase: m.Saldo.String(), CostoUnitario: texto(m.Costo),
			CostoPromedioResultante: texto(m.PromedioResultante), FechaNegocio: string(m.FechaNegocio), RegistradoEn: m.RegistradoEn,
		}
		if o := m.Origen; o != nil {
			mv.Origen = &OrigenVista{ProductoUnidadID: o.UnidadID, Cantidad: o.Cantidad.String(), Factor: o.Factor.String()}
		}
		v.Movimientos = append(v.Movimientos, mv)
	}
	return v
}

// VistaExistencia para los eventos de stock.
func VistaExistencia(e dominio.Existencia) ExistenciaVista {
	return ExistenciaVista{
		ProductoID: e.ProductoID, EstablecimientoID: e.EstablecimientoID, Fisico: e.Fisico.String(), Reservado: e.Reservado.String(),
		Disponible: e.Disponible().String(), Minimo: texto(e.Minimo), Estado: string(e.Estado()), CostoPromedio: texto(e.CostoPromedio),
		Version: e.Version,
	}
}

// VistaLote para la respuesta REST y el evento.
func VistaLote(l dominio.Lote) LoteVista {
	return LoteVista{
		ID: l.ID, ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID, Codigo: l.Codigo, FechaIngreso: l.FechaIngreso,
		FechaVencimiento: l.FechaVencimiento, Fisico: l.Fisico.String(), Reservado: l.Reservado.String(), Orden: l.Orden,
		Activo: l.Activo, Version: l.Version,
	}
}

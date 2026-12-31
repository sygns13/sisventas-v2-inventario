package aplicacion

import (
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Tipos de los eventos que publica Inventario (07-inventario design §5).
const (
	TipoMovimientoRegistrado    = "pe.sisventas.inventario.MovimientoInventarioRegistrado.v1"
	TipoStockActualizado        = "pe.sisventas.inventario.StockActualizado.v1"
	TipoStockBajoMinimo         = "pe.sisventas.inventario.StockBajoMinimo.v1"
	TipoLoteActualizado         = "pe.sisventas.inventario.LoteActualizado.v1"
	TipoStockReservado          = "pe.sisventas.inventario.StockReservado.v1"
	TipoStockInsuficiente       = "pe.sisventas.inventario.StockInsuficiente.v1"
	TipoReservaLiberada         = "pe.sisventas.inventario.ReservaLiberada.v1"
	TipoStockDescontado         = "pe.sisventas.inventario.StockDescontado.v1"
	TipoDescuadre               = "pe.sisventas.inventario.DescuadreInventario.v1"
	TipoReversionRechazada      = "pe.sisventas.inventario.ReversionIngresoRechazada.v1"
	TipoTransferenciaRegistrada = "pe.sisventas.inventario.TransferenciaRegistrada.v1"
	TipoEstadoActualizado       = "pe.sisventas.inventario.EstadoInventarioActualizado.v1"
	TipoInventarioSnapshot      = "pe.sisventas.inventario.InventarioSnapshot.v1"
)

// DocumentoVista = DocumentoMovimiento de _tipos/inventario.
type DocumentoVista struct {
	ID                       uuid.UUID         `json:"id"`
	Tipo                     string            `json:"tipo"`
	EstablecimientoID        uuid.UUID         `json:"establecimientoId"`
	EstablecimientoDestinoID *uuid.UUID        `json:"establecimientoDestinoId"`
	MotivoCodigo             *string           `json:"motivoCodigo"`
	Motivo                   *string           `json:"motivo"`
	Referencia               *ReferenciaVista  `json:"referencia"`
	EsConteoInicial          bool              `json:"esConteoInicial"`
	CreadoPor                *string           `json:"creadoPor"`
	CreadoEn                 time.Time         `json:"creadoEn"`
	Movimientos              []MovimientoVista `json:"movimientos"`
}

// ReferenciaVista: la venta o compra que originó el documento.
type ReferenciaVista struct {
	Tipo   string  `json:"tipo"`
	ID     string  `json:"id"`
	Numero *string `json:"numero"`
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

// opcional: nil si es vacío.
func opcional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// VistaDocumento para el evento.
func VistaDocumento(d dominio.Documento) DocumentoVista {
	v := DocumentoVista{
		ID: d.ID, Tipo: string(d.Tipo), EstablecimientoID: d.EstablecimientoID, EstablecimientoDestinoID: d.DestinoID, MotivoCodigo: opcional(d.MotivoCodigo), Motivo: d.Motivo,
		EsConteoInicial: d.EsConteoInicial, CreadoPor: opcional(d.CreadoPor), CreadoEn: d.CreadoEn,
		Movimientos: make([]MovimientoVista, 0, len(d.Movimientos)),
	}
	if r := d.Referencia; r != nil {
		v.Referencia = &ReferenciaVista{Tipo: r.Tipo, ID: r.ID, Numero: opcional(r.Numero)}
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

// ReservadoVista = data de StockReservado.
type ReservadoVista struct {
	VentaID   uuid.UUID             `json:"ventaId"`
	ReservaID uuid.UUID             `json:"reservaId"`
	ExpiraEn  time.Time             `json:"expiraEn"`
	Lineas    []LineaReservadaVista `json:"lineas"`
}

// LineaReservadaVista = LineaReserva de _tipos/inventario.
type LineaReservadaVista struct {
	LineaID           string               `json:"lineaId"`
	ProductoID        uuid.UUID            `json:"productoId"`
	EstablecimientoID uuid.UUID            `json:"establecimientoId"`
	CantidadBase      string               `json:"cantidadBase"`
	Lotes             []LoteReservadoVista `json:"lotes"`
}

// LoteReservadoVista: lo que una línea toma de un lote.
type LoteReservadoVista struct {
	LoteID       uuid.UUID `json:"loteId"`
	CantidadBase string    `json:"cantidadBase"`
}

// InsuficienteVista = data de StockInsuficiente y de DescuadreInventario.
type InsuficienteVista struct {
	VentaID uuid.UUID            `json:"ventaId"`
	Lineas  []LineaFaltanteVista `json:"lineas"`
}

// LineaFaltanteVista = LineaFaltante de _tipos/inventario.
type LineaFaltanteVista struct {
	LineaID           string     `json:"lineaId,omitempty"`
	ProductoID        uuid.UUID  `json:"productoId"`
	EstablecimientoID uuid.UUID  `json:"establecimientoId"`
	LoteID            *uuid.UUID `json:"loteId"`
	Solicitado        string     `json:"solicitado"`
	Disponible        string     `json:"disponible"`
}

// LiberadaVista = data de ReservaLiberada.
type LiberadaVista struct {
	VentaID   uuid.UUID `json:"ventaId"`
	ReservaID uuid.UUID `json:"reservaId"`
	Motivo    string    `json:"motivo"`
}

// DescontadoVista = data de StockDescontado. ReservaID nil: se descontó sin
// reserva vigente.
type DescontadoVista struct {
	VentaID   uuid.UUID              `json:"ventaId"`
	ReservaID *uuid.UUID             `json:"reservaId"`
	Lineas    []LineaDescontadaVista `json:"lineas"`
}

// LineaDescontadaVista = LineaDescontada de _tipos/inventario.
type LineaDescontadaVista struct {
	LineaID           string     `json:"lineaId"`
	ProductoID        uuid.UUID  `json:"productoId"`
	EstablecimientoID uuid.UUID  `json:"establecimientoId"`
	LoteID            *uuid.UUID `json:"loteId"`
	CantidadBase      string     `json:"cantidadBase"`
	CostoUnitario     *string    `json:"costoUnitario"`
}

// Motivos de ReversionIngresoRechazada.
const (
	MotivoStockInsuficiente   = "STOCK_INSUFICIENTE"
	MotivoIngresoNoRegistrado = "INGRESO_NO_REGISTRADO"
)

// RechazadaVista = data de ReversionIngresoRechazada.
type RechazadaVista struct {
	CompraID uuid.UUID            `json:"compraId"`
	Motivo   string               `json:"motivo"`
	Lineas   []LineaFaltanteVista `json:"lineas"`
}

// TransferenciaVista = data de TransferenciaRegistrada: con lo que Facturación
// necesita para la guía de remisión.
type TransferenciaVista struct {
	TransferenciaID uuid.UUID               `json:"transferenciaId"`
	Origen          PuntoVista              `json:"origen"`
	Destino         PuntoVista              `json:"destino"`
	Lineas          []LineaTransferidaVista `json:"lineas"`
	RequiereGuia    bool                    `json:"requiereGuia"`
	MotivoTraslado  string                  `json:"motivoTraslado,omitempty"`
	DatosTraslado   *dominio.DatosTraslado  `json:"datosTraslado,omitempty"`
}

// PuntoVista = PuntoTraslado de _tipos/traslado.
type PuntoVista struct {
	EstablecimientoID uuid.UUID `json:"establecimientoId"`
	CodigoSunat       string    `json:"codigoSunat"`
	Nombre            string    `json:"nombre"`
	Direccion         string    `json:"direccion"`
	Ubigeo            string    `json:"ubigeo"`
}

// LineaTransferidaVista: una por línea pedida, en su unidad.
type LineaTransferidaVista struct {
	ProductoID   uuid.UUID  `json:"productoId"`
	Codigo       string     `json:"codigo"`
	Descripcion  string     `json:"descripcion"`
	UnidadSunat  string     `json:"unidadSunat"`
	Cantidad     string     `json:"cantidad"`
	CantidadBase string     `json:"cantidadBase"`
	LoteID       *uuid.UUID `json:"loteId"` // nil también si salió de varios
}

func vistaPunto(e Establecimiento) PuntoVista {
	return PuntoVista{EstablecimientoID: e.ID, CodigoSunat: e.CodigoSunat, Nombre: e.Nombre, Direccion: e.Direccion, Ubigeo: e.Ubigeo}
}

package aplicacion

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// EstadoInventario del tenant (H-INV-09, ADR-014).
type EstadoInventario string

// Estados del inventario. Vacío: aún no llegó la réplica de Organización; se
// trata como encendido, igual que en Catálogo.
const (
	Activo        EstadoInventario = "ACTIVO"
	Apagado       EstadoInventario = "APAGADO"
	Inicializando EstadoInventario = "INICIALIZANDO"
)

// Repositorio abre transacciones del tenant del contexto.
type Repositorio interface {
	// EnTx ejecuta fn en una transacción con RLS del tenant del contexto:
	// commit si devuelve nil, rollback si no. Ante un deadlock o un conflicto de
	// serialización vuelve a ejecutar fn desde cero (INV-NF3).
	EnTx(ctx context.Context, fn func(tx Tx) error) error
}

// Tx: lo que los casos de uso hacen dentro de una transacción. Los métodos
// …ParaActualizar bloquean las filas hasta el fin de la transacción.
type Tx interface {
	Asignaciones

	// EstadoInventario del tenant. INICIALIZANDO lo devuelve con la fila
	// bloqueada en modo compartido: no cambia hasta el fin de la transacción. Va
	// antes que cualquier otro bloqueo.
	EstadoInventario(ctx context.Context) (EstadoInventario, error)
	// EstadoInventarioParaActualizar espera a quienes lo comparten.
	EstadoInventarioParaActualizar(ctx context.Context) (EstadoInventario, error)
	// EstablecimientoActivo: existe es false si no está en la réplica.
	EstablecimientoActivo(ctx context.Context, id uuid.UUID) (activo, existe bool, err error)
	// Productos con sus unidades; los que no existen faltan en el mapa.
	Productos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]dominio.Producto, error)
	// Ahora: reloj de la BD (INV-R8). Leído con las existencias bloqueadas, el
	// orden de registro del kardex coincide con el de sus saldos.
	Ahora(ctx context.Context) (time.Time, error)

	// CrearExistencias crea en 0 las que falten, para poder bloquearlas.
	CrearExistencias(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) error
	// ExistenciasParaActualizar: las que no existen faltan en el resultado. Sin
	// Minimo, que es del producto.
	ExistenciasParaActualizar(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) ([]dominio.Existencia, error)
	// LotesParaActualizar: los de ids y todos los que tienen disponible de los
	// productos de elegir en el establecimiento.
	LotesParaActualizar(ctx context.Context, establecimiento uuid.UUID, ids, elegir []uuid.UUID) ([]dominio.Lote, error)
	// MayorOrden de los lotes activos de cada producto; sin lotes, falta en el mapa.
	MayorOrden(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) (map[uuid.UUID]int, error)
	// CodigosLoteEnUso: cuáles ya tiene otro lote (≠ excluir) de su producto en
	// el establecimiento, sin distinguir mayúsculas.
	CodigosLoteEnUso(ctx context.Context, establecimiento uuid.UUID, codigos []CodigoLote, excluir uuid.UUID) (map[CodigoLote]bool, error)
	// LoteParaActualizar devuelve dominio.ErrNoEncontrado si no existe en el tenant.
	LoteParaActualizar(ctx context.Context, id uuid.UUID) (dominio.Lote, error)
	// EstablecimientosDeLotes: los de esos lotes, sin repetir.
	EstablecimientosDeLotes(ctx context.Context, lotes []uuid.UUID) ([]uuid.UUID, error)
	LotesActivosParaActualizar(ctx context.Context, establecimiento, producto uuid.UUID) ([]dominio.Lote, error)

	InsertarLotes(ctx context.Context, ls []dominio.Lote) error
	GuardarLotes(ctx context.Context, ls []dominio.Lote) error
	// GuardarExistencias escribe físico, reservado, costo promedio y versión.
	GuardarExistencias(ctx context.Context, es []dominio.Existencia) error
	// InsertarDocumento con sus movimientos.
	InsertarDocumento(ctx context.Context, d dominio.Documento) error

	// UltimaReserva de la venta con sus líneas, bloqueada; nil si no tiene.
	// Serializa todo lo que se haga con esa venta hasta el fin de la transacción.
	UltimaReserva(ctx context.Context, venta uuid.UUID) (*dominio.Reserva, error)
	// ReservaVencida bloquea la reserva si sigue vigente y vencía a esa hora; nil
	// si no, o si otra transacción la tiene.
	ReservaVencida(ctx context.Context, id uuid.UUID, hasta time.Time) (*dominio.Reserva, error)
	// InsertarReserva con sus líneas.
	InsertarReserva(ctx context.Context, r dominio.Reserva) error
	// CerrarReserva pasa una reserva VIGENTE a r.Estado y r.Motivo.
	CerrarReserva(ctx context.Context, r dominio.Reserva) error
	// DocumentosDeVenta: el de su salida y el de su reversión, si existen, sin
	// movimientos.
	DocumentosDeVenta(ctx context.Context, venta uuid.UUID) (map[dominio.TipoDocumento]dominio.Documento, error)
	// MovimientosDe un documento, los de ese tipo.
	MovimientosDe(ctx context.Context, d dominio.Documento, tipo dominio.TipoMovimiento) ([]dominio.Movimiento, error)

	// DocumentosDeRecepcion: el de su ingreso y el de su reversión, si existen,
	// sin movimientos. Serializa todo lo que se haga con esa compra hasta el fin
	// de la transacción.
	DocumentosDeRecepcion(ctx context.Context, compra, recepcion uuid.UUID) (map[dominio.TipoDocumento]dominio.Documento, error)
	// LotesPorCodigo: el id de los que existen, sin distinguir mayúsculas.
	LotesPorCodigo(ctx context.Context, establecimiento uuid.UUID, codigos []CodigoLote) (map[CodigoLote]uuid.UUID, error)
	// GuardarCostosReposicion reemplaza el de cada unidad.
	GuardarCostosReposicion(ctx context.Context, cs []CostoReposicion, en time.Time) error

	// Establecimientos: los que no están en la réplica faltan en el mapa.
	Establecimientos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Establecimiento, error)
	// FacturacionActiva: el módulo de facturación electrónica; true si aún no se
	// conoce.
	FacturacionActiva(ctx context.Context) (bool, error)
	// GuiaParaActualizar de una transferencia; dominio.ErrNoEncontrado si no
	// existe o no lleva guía.
	GuiaParaActualizar(ctx context.Context, transferencia uuid.UUID) (dominio.Guia, error)
	GuardarGuia(ctx context.Context, transferencia uuid.UUID, g dominio.Guia) error

	// OmitirEvento lo registra para la auditoría y los avisos del conteo inicial
	// (H-INV-09).
	OmitirEvento(ctx context.Context, e EventoRecibido, s StockOmitido) error
	// StockDeVenta: lo que movió una venta, descontada u omitida; sin productos
	// si no movió nada.
	StockDeVenta(ctx context.Context, venta uuid.UUID) (StockOmitido, error)

	// GuardarLineasConteo del conteo inicial en curso; contar otra vez actualiza
	// la hora.
	GuardarLineasConteo(ctx context.Context, establecimiento uuid.UUID, ls []Contado, en time.Time) error
	// CerrarConteoInicial del establecimiento; nuevo es false si ya estaba cerrado.
	CerrarConteoInicial(ctx context.Context, establecimiento uuid.UUID, actor string) (nuevo bool, err error)
	EstablecimientosActivosConteo(ctx context.Context) ([]EstablecimientoConteo, error)
	// AvisosConteoInicial de esos establecimientos: los primeros maximo y cuántos hay.
	AvisosConteoInicial(ctx context.Context, establecimientos []uuid.UUID, maximo int32) (avisos []AvisoConteo, total int, err error)
	// ActivarInventario pasa de INICIALIZANDO a ACTIVO y publica el estado.
	ActivarInventario(ctx context.Context) error

	// Publicar encola los eventos en el outbox, en orden (ADR-015).
	Publicar(ctx context.Context, evs ...Evento) error
}

// CodigoLote de un producto.
type CodigoLote struct {
	ProductoID uuid.UUID `json:"producto_id"`
	Codigo     string    `json:"codigo"`
}

// Establecimiento: sus datos para la guía de remisión.
type Establecimiento struct {
	ID                                     uuid.UUID
	CodigoSunat, Nombre, Direccion, Ubigeo string
}

// CostoReposicion de una unidad, según su última compra (R596), sin IGV.
type CostoReposicion struct {
	ProductoID uuid.UUID
	UnidadID   uuid.UUID
	Costo      dominio.Decimal
}

// EventoRecibido identifica un evento de otro servicio.
type EventoRecibido struct {
	ID      uuid.UUID
	Tipo    string
	Version int64 // la de su agregado
}

// StockOmitido: el stock que un evento omitido habría cambiado. ReferenciaID es
// la venta o la compra; sin productos, el evento no movía stock.
type StockOmitido struct {
	ReferenciaID, EstablecimientoID uuid.UUID
	Productos                       []uuid.UUID
}

// Evento para el outbox: Data es el estado completo del agregado.
type Evento struct {
	Tipo     string
	Agregado uuid.UUID
	Version  int64
	Data     any
}

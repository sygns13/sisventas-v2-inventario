package aplicacion

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Lecturas: puerto de solo lectura del subgrafo GraphQL (H-INV-08). Cada
// llamada corre en una transacción del tenant del contexto (RLS, ADR-005). Las
// que reciben varios ids o claves son los lotes de los DataLoader: devuelven
// solo lo que existe en el tenant. Con el módulo apagado no hay existencias ni
// lotes; el kardex y las transferencias se siguen viendo (R649).
type Lecturas interface {
	Asignaciones

	// Inventario: la página y el total. Un producto que nunca tuvo stock va en 0.
	Inventario(ctx context.Context, f FiltroInventario) ([]dominio.Existencia, int, error)
	ConteosPorEstado(ctx context.Context, establecimiento uuid.UUID) (ConteosEstado, error)
	Existencias(ctx context.Context, claves []ClaveExistencia) ([]dominio.Existencia, error)
	// ExistenciasDeProductos en los establecimientos del usuario, por su código.
	ExistenciasDeProductos(ctx context.Context, productos []uuid.UUID, de Asignacion) ([]dominio.Existencia, error)
	// LotesDeExistencias en orden de salida; vigentes: los activos que no
	// vencieron antes de hoy.
	LotesDeExistencias(ctx context.Context, claves []ClaveExistencia, vigentes bool, hoy dominio.Fecha) ([]dominio.Lote, error)
	Lotes(ctx context.Context, f FiltroLotes) ([]dominio.Lote, int, error)
	// LotesPorID también con el módulo apagado: los cita el kardex.
	LotesPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Lote, error)
	Movimientos(ctx context.Context, f FiltroMovimientos) ([]MovimientoKardex, int, error)
	MovimientosDeDocumentos(ctx context.Context, documentos []uuid.UUID) ([]MovimientoKardex, error)
	// DocumentosPorID, sin movimientos.
	DocumentosPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Documento, error)
	// DocumentosDelDia, sin movimientos; también las transferencias que llegan.
	DocumentosDelDia(ctx context.Context, establecimiento uuid.UUID, r Rango, t Tramo) ([]dominio.Documento, int, error)
	// Transferencias, sin movimientos.
	Transferencias(ctx context.Context, f FiltroTransferencias) ([]dominio.Documento, int, error)
	// Estado del inventario; vacío si aún no llegó la réplica de Organización.
	Estado(ctx context.Context) (EstadoInventario, error)
	// AvanceConteo de los establecimientos activos, con a lo más maximo avisos
	// cada uno; nil si el inventario no está INICIALIZANDO.
	AvanceConteo(ctx context.Context, maximo int32) ([]AvanceConteo, error)
}

// ClaveExistencia identifica una existencia dentro del tenant (INV-R1).
type ClaveExistencia struct {
	ProductoID        uuid.UUID `json:"producto_id"`
	EstablecimientoID uuid.UUID `json:"establecimiento_id"`
}

// MovimientoKardex: un movimiento con el documento al que pertenece.
type MovimientoKardex struct {
	DocumentoID uuid.UUID
	dominio.Movimiento
}

// ConteosEstado de un establecimiento: los filtros de la pantalla (L4).
type ConteosEstado struct{ Todos, Bajo, Agotado int }

// AvanceConteo del conteo inicial en un establecimiento.
type AvanceConteo struct {
	EstablecimientoID   uuid.UUID
	CerradoEn           *time.Time // nil = abierto
	Contados, PorContar int        // productos
	Avisos              []AvisoConteo
	TotalAvisos         int
}

// Tramo de un listado.
type Tramo struct{ Limite, Desde int }

// Rango de instantes: Desde inclusive, Hasta exclusive.
type Rango struct{ Desde, Hasta time.Time }

// FiltroInventario ya validado; Palabras vacío = sin búsqueda.
type FiltroInventario struct {
	Tramo
	EstablecimientoID    uuid.UUID
	Estado               *dominio.EstadoStock
	CategoriaID, MarcaID *uuid.UUID
	Palabras             []string
}

// FiltroLotes ya validado. Un lote sin vencimiento cumple si SinVencimiento.
type FiltroLotes struct {
	Tramo
	De                            Asignacion // solo los suyos
	EstablecimientoID, ProductoID *uuid.UUID
	Activo                        *bool
	ConStock, SinVencimiento      bool
	VenceDesde, VenceHasta        *dominio.Fecha // inclusive; nil = sin límite
}

// FiltroMovimientos ya validado; Tipos nil = todos.
type FiltroMovimientos struct {
	Tramo
	Rango
	De                            Asignacion // solo los suyos
	EstablecimientoID, ProductoID *uuid.UUID
	Tipos                         []string
}

// FiltroTransferencias ya validado.
type FiltroTransferencias struct {
	Tramo
	Rango
	De                Asignacion // solo las que salen de uno suyo o llegan a uno suyo
	EstablecimientoID *uuid.UUID // origen o destino
	EstadoGuia        *dominio.EstadoGuia
}

const (
	// TamanoMaximo de una página (el del SDL).
	TamanoMaximo = 100

	buscarMaximo = 200
	diasRango    = 30 // sin fechas: los últimos
	maxDiasRango = 366

	msgIdentificador = "Identificador inválido."
)

// Consultas: casos de uso de lectura del subgrafo. Los permisos los verifica
// cada resolver; aquí, los establecimientos del usuario (de) y las reglas de
// paginación, fechas y búsqueda.
type Consultas struct {
	l             Lecturas
	diasPorVencer int
	ahora         func() time.Time
}

// NuevasConsultas crea las consultas sobre el puerto. diasPorVencer: con
// cuántos días de anticipación un lote está por vencer (design §7).
func NuevasConsultas(l Lecturas, diasPorVencer int) (*Consultas, error) {
	if diasPorVencer < 0 || diasPorVencer > maxDiasRango {
		return nil, fmt.Errorf("aplicacion: los días por vencer deben estar entre 0 y %d, no %d", maxDiasRango, diasPorVencer)
	}
	return &Consultas{l: l, diasPorVencer: diasPorVencer, ahora: time.Now}, nil
}

// Lecturas expone el puerto para los DataLoader del adaptador.
func (c *Consultas) Lecturas() Lecturas { return c.l }

// Hoy en Lima (INV-R8).
func (c *Consultas) Hoy() dominio.Fecha { return dominio.FechaLima(c.ahora()) }

// Situacion del lote hoy.
func (c *Consultas) Situacion(l dominio.Lote) dominio.SituacionLote {
	return l.Situacion(c.Hoy(), c.diasPorVencer)
}

// PedidoPagina: la página pedida, sin validar.
type PedidoPagina struct{ Pagina, Tamano int }

func (p PedidoPagina) tramo(errs dominio.Errores) Tramo {
	if p.Pagina < 0 || p.Pagina > math.MaxInt32/TamanoMaximo {
		errs.Agregar("pagina", "Fuera de rango.")
	}
	if p.Tamano < 1 || p.Tamano > TamanoMaximo {
		errs.Agregar("tamano", fmt.Sprintf("Debe estar entre 1 y %d.", TamanoMaximo))
	}
	return Tramo{Limite: p.Tamano, Desde: p.Pagina * p.Tamano}
}

func identificador(errs dominio.Errores, campo, v string) uuid.UUID {
	id, err := uuid.Parse(v)
	if err != nil {
		errs.Agregar(campo, msgIdentificador)
	}
	return id
}

func identificadorOpcional(errs dominio.Errores, campo string, v *string) *uuid.UUID {
	if v == nil {
		return nil
	}
	return new(identificador(errs, campo, *v))
}

// Identificador lee el argumento de un campo.
func Identificador(campo, v string) (uuid.UUID, error) {
	errs := dominio.Errores{}
	id := identificador(errs, campo, v)
	return id, errs.Err()
}

func palabras(errs dominio.Errores, buscar *string) []string {
	if buscar == nil {
		return []string{}
	}
	switch {
	case utf8.RuneCountInString(*buscar) > buscarMaximo:
		errs.Agregar("buscar", fmt.Sprintf("Máximo %d caracteres.", buscarMaximo))
	case !utf8.ValidString(*buscar) || strings.ContainsRune(*buscar, 0):
		errs.Agregar("buscar", "Tiene caracteres no permitidos.")
	}
	ps := strings.FieldsFunc(*buscar, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	slices.Sort(ps)
	return slices.Compact(ps)
}

// rango de fechas de negocio, inclusive. Sin desde: los últimos 30 días hasta
// hasta; sin hasta: hasta hoy.
func (c *Consultas) rango(errs dominio.Errores, desde, hasta *dominio.Fecha) Rango {
	h := c.Hoy()
	if hasta != nil {
		h = *hasta
	}
	d := h.MasDias(1 - diasRango)
	if desde != nil {
		d = *desde
	}
	switch {
	case d > h:
		errs.Agregar("desde", "No puede ser posterior a la fecha final.")
	case d.MasDias(maxDiasRango) <= h:
		errs.Agregar("desde", "El rango máximo es de un año.")
	}
	return Rango{Desde: d.Inicio(), Hasta: h.MasDias(1).Inicio()}
}

// PedidoInventario: argumentos de inventario, sin validar.
type PedidoInventario struct {
	PedidoPagina
	EstablecimientoID    string
	Estado               *dominio.EstadoStock
	CategoriaID, MarcaID *string
	Buscar               *string
}

// Inventario: página de productos de un establecimiento, por nombre.
func (c *Consultas) Inventario(ctx context.Context, de Asignacion, p PedidoInventario) ([]dominio.Existencia, int, error) {
	errs := dominio.Errores{}
	f := FiltroInventario{
		Tramo: p.tramo(errs), EstablecimientoID: identificador(errs, "establecimientoId", p.EstablecimientoID), Estado: p.Estado,
		CategoriaID: identificadorOpcional(errs, "categoriaId", p.CategoriaID), MarcaID: identificadorOpcional(errs, "marcaId", p.MarcaID),
		Palabras: palabras(errs, p.Buscar),
	}
	if err := errs.Err(); err != nil {
		return nil, 0, err
	}
	if err := de.Exigir(f.EstablecimientoID); err != nil {
		return nil, 0, err
	}
	return c.l.Inventario(ctx, f)
}

// ConteosPorEstado de un establecimiento.
func (c *Consultas) ConteosPorEstado(ctx context.Context, de Asignacion, establecimiento string) (ConteosEstado, error) {
	id, err := Identificador("establecimientoId", establecimiento)
	if err == nil {
		err = de.Exigir(id)
	}
	if err != nil {
		return ConteosEstado{}, err
	}
	return c.l.ConteosPorEstado(ctx, id)
}

// PedidoLotes: argumentos de lotes, sin validar.
type PedidoLotes struct {
	PedidoPagina
	EstablecimientoID, ProductoID *string
	Situacion                     *dominio.SituacionLote
	Activo                        *bool
	ConStock                      bool
}

// Lotes: página de lotes, primero los que vencen antes.
func (c *Consultas) Lotes(ctx context.Context, de Asignacion, p PedidoLotes) ([]dominio.Lote, int, error) {
	errs := dominio.Errores{}
	f := FiltroLotes{
		Tramo: p.tramo(errs), De: de, EstablecimientoID: identificadorOpcional(errs, "establecimientoId", p.EstablecimientoID),
		ProductoID: identificadorOpcional(errs, "productoId", p.ProductoID), Activo: p.Activo, ConStock: p.ConStock,
	}
	if err := errs.Err(); err != nil {
		return nil, 0, err
	}
	if err := de.exigirPedido(f.EstablecimientoID); err != nil {
		return nil, 0, err
	}
	hoy := c.Hoy()
	limite := hoy.MasDias(c.diasPorVencer)
	switch {
	case p.Situacion == nil:
		f.SinVencimiento = true
	case *p.Situacion == dominio.LoteVencido:
		f.VenceHasta = new(hoy.MasDias(-1))
	case *p.Situacion == dominio.LotePorVencer:
		f.VenceDesde, f.VenceHasta = &hoy, &limite
	default:
		f.SinVencimiento, f.VenceDesde = true, new(limite.MasDias(1))
	}
	return c.l.Lotes(ctx, f)
}

// PedidoMovimientos: argumentos de movimientos, sin validar.
type PedidoMovimientos struct {
	PedidoPagina
	EstablecimientoID, ProductoID *string
	Tipos                         []dominio.TipoMovimiento
	Desde, Hasta                  *dominio.Fecha
}

// Movimientos: página del kardex, del más reciente al más antiguo.
func (c *Consultas) Movimientos(ctx context.Context, de Asignacion, p PedidoMovimientos) ([]MovimientoKardex, int, error) {
	errs := dominio.Errores{}
	f := FiltroMovimientos{
		Tramo: p.tramo(errs), Rango: c.rango(errs, p.Desde, p.Hasta), De: de,
		EstablecimientoID: identificadorOpcional(errs, "establecimientoId", p.EstablecimientoID),
		ProductoID:        identificadorOpcional(errs, "productoId", p.ProductoID),
	}
	if err := errs.Err(); err != nil {
		return nil, 0, err
	}
	if err := de.exigirPedido(f.EstablecimientoID); err != nil {
		return nil, 0, err
	}
	for _, t := range p.Tipos {
		f.Tipos = append(f.Tipos, string(t))
	}
	return c.l.Movimientos(ctx, f)
}

// MovimientosHoy: página de los documentos del día de un establecimiento.
func (c *Consultas) MovimientosHoy(ctx context.Context, de Asignacion, establecimiento string, p PedidoPagina) ([]dominio.Documento, int, error) {
	errs := dominio.Errores{}
	t, id := p.tramo(errs), identificador(errs, "establecimientoId", establecimiento)
	if err := errs.Err(); err != nil {
		return nil, 0, err
	}
	if err := de.Exigir(id); err != nil {
		return nil, 0, err
	}
	hoy := c.Hoy()
	return c.l.DocumentosDelDia(ctx, id, Rango{Desde: hoy.Inicio(), Hasta: hoy.MasDias(1).Inicio()}, t)
}

// PedidoTransferencias: argumentos de transferencias, sin validar.
type PedidoTransferencias struct {
	PedidoPagina
	EstablecimientoID *string
	Desde, Hasta      *dominio.Fecha
	EstadoGuia        *dominio.EstadoGuia
}

// Transferencias: página, de la más reciente a la más antigua.
func (c *Consultas) Transferencias(ctx context.Context, de Asignacion, p PedidoTransferencias) ([]dominio.Documento, int, error) {
	errs := dominio.Errores{}
	f := FiltroTransferencias{
		Tramo: p.tramo(errs), Rango: c.rango(errs, p.Desde, p.Hasta), De: de,
		EstablecimientoID: identificadorOpcional(errs, "establecimientoId", p.EstablecimientoID), EstadoGuia: p.EstadoGuia,
	}
	if err := errs.Err(); err != nil {
		return nil, 0, err
	}
	if err := de.exigirPedido(f.EstablecimientoID); err != nil {
		return nil, 0, err
	}
	return c.l.Transferencias(ctx, f)
}

// Estado del inventario. Sin réplica de Organización se trata como encendido.
func (c *Consultas) Estado(ctx context.Context) (EstadoInventario, error) {
	e, err := c.l.Estado(ctx)
	if err == nil && e == "" {
		e = Activo
	}
	return e, err
}

// ConteoInicial: el avance por establecimiento activo; nil si no hay uno en
// curso (H-INV-09).
func (c *Consultas) ConteoInicial(ctx context.Context) ([]AvanceConteo, error) {
	return c.l.AvanceConteo(ctx, maxAvisos)
}

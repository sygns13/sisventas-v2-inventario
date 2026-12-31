package aplicacion

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

const (
	// maxLineas de un documento (maxItems del contrato).
	maxLineas = 500
	// maxMovimientos por documento: MovimientoInventarioRegistrado los lleva
	// todos y NATS admite 1 MB por mensaje (cada uno ocupa hasta ~560 bytes).
	maxMovimientos = 1500
	// loteEventos: eventos que se encolan por vez.
	loteEventos = 500
)

const (
	msgNoExisteProducto = "El producto no existe."
	msgNoExisteUnidad   = "La unidad no es del producto."
	msgNoExisteLote     = "El lote no existe para ese producto y establecimiento."
	msgSinLotes         = "El producto no trabaja con lotes."
	msgRango            = "La cantidad supera el máximo admitido."
	msgBaseCero         = "En la unidad base la cantidad queda en 0."
)

func campoLinea(i int, campo string) string { return fmt.Sprintf("lineas[%d].%s", i, campo) }

// hoja de trabajo de un documento: las filas ya bloqueadas, los movimientos
// que se van aplicando sobre ellas en memoria y los errores por línea.
type hoja struct {
	s         *Servicio
	doc       dominio.Documento
	tipo      dominio.TipoMovimiento // de los movimientos que agrega mover
	hoy       dominio.Fecha
	productos map[uuid.UUID]dominio.Producto
	errs      dominio.Errores

	antes       map[uuid.UUID]dominio.Existencia // por producto
	existencias map[uuid.UUID]*dominio.Existencia
	lotes       map[uuid.UUID]*dominio.Lote
	nuevos      map[uuid.UUID]bool // lotes que crea el documento

	// Lo que cambió, en orden de aparición.
	tocadas      []uuid.UUID
	lotesTocados []uuid.UUID
	yaTocada     map[uuid.UUID]bool // productos y lotes: los UUID no se repiten entre sí
}

// nuevaHoja lee los productos.
func (s *Servicio) nuevaHoja(ctx context.Context, tx Tx, doc dominio.Documento, productos []uuid.UUID) (*hoja, error) {
	ps, err := tx.Productos(ctx, unicos(productos))
	return hojaDe(s, doc, dominio.TipoMovimiento(doc.Tipo), ps, dominio.Errores{}), err
}

func hojaDe(s *Servicio, doc dominio.Documento, tipo dominio.TipoMovimiento, productos map[uuid.UUID]dominio.Producto, errs dominio.Errores) *hoja {
	return &hoja{
		s: s, doc: doc, tipo: tipo, productos: productos, errs: errs,
		antes: map[uuid.UUID]dominio.Existencia{}, existencias: map[uuid.UUID]*dominio.Existencia{},
		lotes: map[uuid.UUID]*dominio.Lote{}, nuevos: map[uuid.UUID]bool{}, yaTocada: map[uuid.UUID]bool{},
	}
}

// abrirHoja de un documento que registra un usuario: además comprueba el
// establecimiento (R176: solo activo). Sus errores quedan en errs.
func (s *Servicio) abrirHoja(ctx context.Context, tx Tx, doc dominio.Documento, productos []uuid.UUID) (*hoja, error) {
	h, err := s.nuevaHoja(ctx, tx, doc, productos)
	if err != nil {
		return nil, err
	}
	activo, existe, err := tx.EstablecimientoActivo(ctx, doc.EstablecimientoID)
	switch {
	case err != nil:
		return nil, err
	case !existe:
		h.errs.Agregar("establecimientoId", "El establecimiento no existe.")
	case !activo:
		h.errs.Agregar("establecimientoId", "El establecimiento está inactivo: solo admite transferencias.")
	}
	return h, nil
}

// aBase convierte una cantidad a unidad base; un error queda en campo.
func (h *hoja) aBase(campo string, cantidad, factor dominio.Decimal) dominio.Decimal {
	base, err := cantidad.Por(factor)
	switch {
	case err != nil:
		h.errs.Agregar(campo, msgRango)
	case base == 0 && cantidad > 0:
		h.errs.Agregar(campo, msgBaseCero)
	}
	return base
}

// bloquear toma las existencias de los productos (creando las de crear) y los
// lotes, en ese orden, y fija la hora del documento.
func (h *hoja) bloquear(ctx context.Context, tx Tx, productos, crear, lotes, elegir []uuid.UUID) error {
	if err := h.bloquearExistencias(ctx, tx, productos, crear); err != nil {
		return err
	}
	if err := h.bloquearLotes(ctx, tx, lotes, elegir); err != nil {
		return err
	}
	return h.fijarHora(ctx, tx)
}

func (h *hoja) bloquearExistencias(ctx context.Context, tx Tx, productos, crear []uuid.UUID) error {
	est := h.doc.EstablecimientoID
	if len(crear) > 0 {
		if err := tx.CrearExistencias(ctx, est, unicos(crear)); err != nil {
			return err
		}
	}
	es, err := tx.ExistenciasParaActualizar(ctx, est, unicos(productos))
	if err != nil {
		return err
	}
	for _, e := range es {
		h.ponerExistencia(e)
	}
	for _, p := range productos {
		if h.existencias[p] == nil {
			h.ponerExistencia(dominio.Existencia{ProductoID: p, EstablecimientoID: est})
		}
	}
	return nil
}

// fijarHora del documento, con las existencias ya bloqueadas.
func (h *hoja) fijarHora(ctx context.Context, tx Tx) (err error) {
	h.doc.CreadoEn, err = tx.Ahora(ctx)
	h.hoy = dominio.FechaLima(h.doc.CreadoEn)
	return err
}

// bloquearLotes: los de lotes y los que tienen disponible de los productos de
// elegir. Siempre después de las existencias (INV-NF3).
func (h *hoja) bloquearLotes(ctx context.Context, tx Tx, lotes, elegir []uuid.UUID) error {
	if len(lotes)+len(elegir) == 0 {
		return nil
	}
	ls, err := tx.LotesParaActualizar(ctx, h.doc.EstablecimientoID, unicos(lotes), unicos(elegir))
	for _, l := range ls {
		h.lotes[l.ID] = &l
	}
	return err
}

func (h *hoja) ponerExistencia(e dominio.Existencia) {
	e.Minimo = h.productos[e.ProductoID].Minimo
	h.antes[e.ProductoID] = e
	h.existencias[e.ProductoID] = &e
}

// lote bloqueado de esa línea; nil (con el error puesto) si no es del
// producto en el establecimiento.
func (h *hoja) lote(i int, id, producto uuid.UUID) *dominio.Lote {
	l := h.lotes[id]
	if l == nil || l.ProductoID != producto || l.EstablecimientoID != h.doc.EstablecimientoID {
		h.errs.Agregar(campoLinea(i, "loteId"), msgNoExisteLote)
		return nil
	}
	return l
}

// lotesDe: los lotes bloqueados del producto en el establecimiento.
func (h *hoja) lotesDe(producto uuid.UUID) []*dominio.Lote {
	var ls []*dominio.Lote
	for _, l := range h.lotes {
		if l.ProductoID == producto && l.EstablecimientoID == h.doc.EstablecimientoID {
			ls = append(ls, l)
		}
	}
	return ls
}

// mover aplica una variación (con signo) a la existencia y al lote, y agrega
// su movimiento (INV-R3). costo es el del movimiento; con ingreso = true
// recalcula el promedio (R596). El llamador ya validó el disponible.
func (h *hoja) mover(producto uuid.UUID, l *dominio.Lote, cantidad dominio.Decimal, costo *dominio.Decimal, ingreso bool, origen *dominio.Origen) error {
	e := h.existencias[producto]
	if ingreso {
		promedio, err := dominio.CostoPromedio(e.Fisico, e.CostoPromedio, cantidad, costo)
		if err != nil {
			return err
		}
		if e.CostoPromedio = promedio; costo == nil {
			costo = promedio
		}
	} else {
		costo = e.CostoPromedio
	}
	return h.registrar(producto, l, cantidad, costo, origen)
}

// registrar aplica la variación con el promedio que ya tiene la existencia.
func (h *hoja) registrar(producto uuid.UUID, l *dominio.Lote, cantidad dominio.Decimal, costo *dominio.Decimal, origen *dominio.Origen) error {
	e := h.existencias[producto]
	fisico, err := e.Fisico.Mas(cantidad)
	if err != nil {
		return err
	}
	id, err := h.s.id()
	if err != nil {
		return err
	}
	m := dominio.Movimiento{
		ID: id, Tipo: h.tipo, ProductoID: producto, EstablecimientoID: h.doc.EstablecimientoID,
		Cantidad: cantidad, Saldo: fisico, Costo: costo, PromedioResultante: e.CostoPromedio, Origen: origen,
		FechaNegocio: h.hoy, RegistradoEn: h.doc.CreadoEn,
	}
	e.Fisico = fisico
	h.tocar(&h.tocadas, producto)
	if l != nil {
		// No desborda: el lote nunca supera a la existencia.
		l.Fisico += cantidad
		l.Activo = l.Activo || cantidad > 0 // un ingreso reactiva el lote (R603)
		m.LoteID = &l.ID
		h.tocar(&h.lotesTocados, l.ID)
	}
	h.doc.Movimientos = append(h.doc.Movimientos, m)
	return nil
}

// reservar suma (o, con signo menos, libera) lo reservado de la existencia y
// del lote. No genera movimiento: el físico no cambia.
func (h *hoja) reservar(producto uuid.UUID, l *dominio.Lote, cantidad dominio.Decimal) {
	h.existencias[producto].Reservado += cantidad
	h.tocar(&h.tocadas, producto)
	if l != nil {
		l.Reservado += cantidad
		h.tocar(&h.lotesTocados, l.ID)
	}
}

func (h *hoja) tocar(lista *[]uuid.UUID, id uuid.UUID) {
	if !h.yaTocada[id] {
		h.yaTocada[id] = true
		*lista = append(*lista, id)
	}
}

// guardar escribe el documento y publica sus eventos. Con algún error
// pendiente no escribe nada.
func (h *hoja) guardar(ctx context.Context, tx Tx) (dominio.Documento, error) {
	return guardarDocumento(ctx, tx, h.doc, h.errs, h)
}

// guardarDocumento escribe doc con los saldos de sus hojas (una por
// establecimiento). Sin movimientos (un conteo sin diferencias, R604) no
// publica nada.
func guardarDocumento(ctx context.Context, tx Tx, doc dominio.Documento, errs dominio.Errores, hs ...*hoja) (dominio.Documento, error) {
	if len(doc.Movimientos) > maxMovimientos {
		errs.Agregar("lineas", fmt.Sprintf("El documento genera más de %d movimientos: divídalo.", maxMovimientos))
	}
	if err := errs.Err(); err != nil {
		return dominio.Documento{}, err
	}
	evs := []Evento{{Tipo: TipoMovimientoRegistrado, Agregado: doc.ID, Version: 1, Data: VistaDocumento(doc)}}
	for _, h := range hs {
		existencias, lotes, err := h.guardarSaldos(ctx, tx)
		if err != nil {
			return dominio.Documento{}, err
		}
		evs = append(evs, h.eventosSaldos(existencias, lotes)...)
	}
	if err := tx.InsertarDocumento(ctx, doc); err != nil {
		return dominio.Documento{}, err
	}
	if len(doc.Movimientos) == 0 {
		return doc, nil
	}
	return doc, publicar(ctx, tx, evs)
}

// guardarSaldos escribe las existencias y los lotes que cambiaron, con una
// versión más, y los devuelve.
func (h *hoja) guardarSaldos(ctx context.Context, tx Tx) (existencias []dominio.Existencia, lotes []dominio.Lote, err error) {
	var insertar, actualizar []dominio.Lote
	for _, id := range h.lotesTocados {
		l := h.lotes[id]
		l.Version++
		if lotes = append(lotes, *l); h.nuevos[id] {
			insertar = append(insertar, *l)
		} else {
			actualizar = append(actualizar, *l)
		}
	}
	for _, p := range h.tocadas {
		e := h.existencias[p]
		e.Version++
		existencias = append(existencias, *e)
	}
	if len(existencias) > 0 {
		if err := tx.GuardarExistencias(ctx, existencias); err != nil {
			return nil, nil, err
		}
	}
	if len(insertar) > 0 {
		if err := tx.InsertarLotes(ctx, insertar); err != nil {
			return nil, nil, err
		}
	}
	if len(actualizar) > 0 {
		if err := tx.GuardarLotes(ctx, actualizar); err != nil {
			return nil, nil, err
		}
	}
	return existencias, lotes, nil
}

// eventosSaldos: el estado de lo que devolvió guardarSaldos (R600, R601).
func (h *hoja) eventosSaldos(existencias []dominio.Existencia, lotes []dominio.Lote) []Evento {
	evs := eventosLote(lotes)
	for _, e := range existencias {
		evs = append(evs, Evento{Tipo: TipoStockActualizado, Agregado: e.ProductoID, Version: e.Version, Data: VistaExistencia(e)})
		if dominio.CruzoMinimo(h.antes[e.ProductoID], e) {
			evs = append(evs, Evento{Tipo: TipoStockBajoMinimo, Agregado: e.ProductoID, Version: e.Version, Data: VistaExistencia(e)})
		}
	}
	return evs
}

func eventosLote(ls []dominio.Lote) []Evento {
	evs := make([]Evento, 0, len(ls))
	for _, l := range ls {
		evs = append(evs, Evento{Tipo: TipoLoteActualizado, Agregado: l.ID, Version: int64(l.Version), Data: VistaLote(l)})
	}
	return evs
}

func publicar(ctx context.Context, tx Tx, evs []Evento) error {
	for lote := range slices.Chunk(evs, loteEventos) {
		if err := tx.Publicar(ctx, lote...); err != nil {
			return err
		}
	}
	return nil
}

// nuevoDocumento con lo común; la hora la fija hoja.bloquear.
func (s *Servicio) nuevoDocumento(tipo dominio.TipoDocumento, actor string, establecimiento uuid.UUID, motivoCodigo string, motivo *string) (dominio.Documento, error) {
	id, err := s.id()
	return dominio.Documento{
		ID: id, Tipo: tipo, EstablecimientoID: establecimiento, MotivoCodigo: motivoCodigo, Motivo: motivo,
		CreadoPor: actor,
	}, err
}

func validarLineas(errs dominio.Errores, n int) {
	switch {
	case n == 0:
		errs.Agregar("lineas", "Debe tener al menos una línea.")
	case n > maxLineas:
		errs.Agregar("lineas", fmt.Sprintf("No puede tener más de %d líneas.", maxLineas))
	}
}

func unicos(ids []uuid.UUID) []uuid.UUID {
	ids = slices.Clone(ids)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(ids)
}

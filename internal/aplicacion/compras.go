package aplicacion

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Compras (H-INV-03). Los casos de uso corren en la transacción del consumidor
// (inbox + efecto + outbox). Orden de los bloqueos: compra → existencias →
// lotes → costos de reposición (INV-NF3).

// Compra: lo que Inventario usa de los eventos de Compras. RecepcionID: una
// compra se puede recibir, revertir y volver a recibir.
type Compra struct {
	ID, RecepcionID, EstablecimientoID uuid.UUID
	Lineas                             []LineaCompra
}

// LineaCompra: Costo es por la unidad de compra, sin IGV.
type LineaCompra struct {
	LineaEvento
	Costo dominio.Decimal
	Lote  *dominio.DatosLote
}

// loteCompra: el lote de una línea, ya validado; sin codigo si no lleva.
type loteCompra struct {
	codigo string
	vence  *dominio.Fecha
}

func (c Compra) referencia() *dominio.Referencia {
	return &dominio.Referencia{Tipo: dominio.ReferenciaCompra, ID: c.ID.String(), RecepcionID: &c.RecepcionID}
}

// stock que cambia su ingreso, o su reversión.
func (c Compra) stock() StockOmitido {
	o := StockOmitido{ReferenciaID: c.ID, EstablecimientoID: c.EstablecimientoID}
	for _, l := range c.Lineas {
		o.Productos = append(o.Productos, l.ProductoID)
	}
	o.Productos = unicos(o.Productos)
	return o
}

// IngresarCompra atiende IngresoMercaderiaRegistrado: suma las existencias,
// crea o reactiva los lotes y actualiza el costo promedio y el de reposición.
// Se aplica aunque el establecimiento esté inactivo: la mercadería ya entró.
func (s *Servicio) IngresarCompra(ctx context.Context, tx Tx, ev EventoRecibido, c Compra) error {
	if len(c.Lineas) > maxMovimientos { // no cabría en un evento
		return dominio.Validacion("lineas", fmt.Sprintf("La compra tiene más de %d líneas.", maxMovimientos))
	}
	if ok, err := s.seControla(ctx, tx, ev, c.stock()); !ok {
		return err
	}
	docs, err := s.recepcion(ctx, tx, c)
	if err != nil {
		return err
	}
	if _, ya := docs[dominio.DocCompra]; ya {
		return nil // repetido
	}
	doc, err := s.nuevoDocumento(dominio.DocCompra, "", c.EstablecimientoID, "", nil)
	if err != nil {
		return err
	}
	doc.Referencia = c.referencia()
	productos := make([]uuid.UUID, len(c.Lineas))
	for i, l := range c.Lineas {
		productos[i] = l.ProductoID
	}
	h, err := s.nuevaHoja(ctx, tx, doc, productos)
	if err != nil {
		return err
	}
	h.tipo = dominio.IngresoCompra
	lotes, err := h.lotesCompra(c)
	if err != nil {
		return err
	}
	if err := h.bloquear(ctx, tx, productos, productos, nil, nil); err != nil {
		return err
	}
	if err := h.ingresarCompra(ctx, tx, c, lotes); err != nil {
		return err
	}
	if err := tx.GuardarCostosReposicion(ctx, costosReposicion(c), h.doc.CreadoEn); err != nil {
		return err
	}
	_, err = h.guardar(ctx, tx)
	if v, ok := errors.AsType[*dominio.ErrValidacion](err); ok {
		// Solo si a la vez renombraron un lote con el código de uno nuevo: al
		// reintentar el evento ya existe. Sin el tipo, para que no sea definitivo.
		return errors.New("aplicacion: ingresar la compra " + c.ID.String() + ": " + v.Error())
	}
	return err
}

// recepcion: los documentos que ya tiene, con la compra bloqueada.
func (s *Servicio) recepcion(ctx context.Context, tx Tx, c Compra) (map[dominio.TipoDocumento]dominio.Documento, error) {
	docs, err := tx.DocumentosDeRecepcion(ctx, c.ID, c.RecepcionID)
	for _, d := range docs {
		if d.Referencia.ID != c.ID.String() {
			return nil, dominio.Validacion("recepcionId", "La recepción es de otra compra.")
		}
	}
	return docs, err
}

// lotesCompra valida el lote de cada línea. Un producto que aún no está en la
// réplica es un error que se reintenta: sin él no se sabe si trabaja con
// lotes. Si no trabaja, el lote de la línea se ignora.
func (h *hoja) lotesCompra(c Compra) ([]loteCompra, error) {
	out := make([]loteCompra, len(c.Lineas))
	for i, l := range c.Lineas {
		p, ok := h.productos[l.ProductoID]
		switch {
		case !ok:
			return nil, fmt.Errorf("aplicacion: el producto %s de la compra %s no está en la réplica", l.ProductoID, c.ID)
		case !p.ControlaLotes:
		case l.Lote == nil:
			h.errs.Agregar(campoLinea(i, "lote"), "El producto trabaja con lotes: falta el lote.")
		default:
			out[i].codigo, out[i].vence = dominio.ValidarLote(h.errs, campoLinea(i, "lote."), *l.Lote)
		}
	}
	return out, h.errs.Err()
}

// ingresarCompra aplica las entradas, con las existencias ya bloqueadas. El
// código decide el lote: el que ya existe, o uno nuevo. Un lote conserva su
// vencimiento; sin él, toma el de la compra.
func (h *hoja) ingresarCompra(ctx context.Context, tx Tx, c Compra, lotes []loteCompra) error {
	var codigos []CodigoLote
	for i, l := range c.Lineas {
		if lotes[i].codigo != "" {
			codigos = append(codigos, CodigoLote{ProductoID: l.ProductoID, Codigo: lotes[i].codigo})
		}
	}
	entrada, err := h.abrirEntrada(ctx, tx, codigos)
	if err != nil {
		return err
	}
	for i, l := range c.Lineas {
		var lote *dominio.Lote
		if lc := lotes[i]; lc.codigo != "" {
			if lote, err = h.loteDeEntrada(entrada, l.ProductoID, lc.codigo, lc.vence); err != nil {
				return err
			}
		}
		costo, err := l.Costo.Entre(l.Factor) // por unidad base
		if err != nil {
			return err
		}
		if err := h.mover(l.ProductoID, lote, l.Base, &costo, true, new(l.origen())); err != nil {
			return err
		}
	}
	return nil
}

// entrada: los lotes a los que entra mercadería por su código.
type entrada struct {
	existentes map[CodigoLote]uuid.UUID
	ordenes    map[uuid.UUID]int
	creados    map[CodigoLote]*dominio.Lote // por código en minúsculas
}

// abrirEntrada busca y bloquea los lotes que ya tienen esos códigos, con las
// existencias ya bloqueadas.
func (h *hoja) abrirEntrada(ctx context.Context, tx Tx, codigos []CodigoLote) (*entrada, error) {
	e := &entrada{creados: map[CodigoLote]*dominio.Lote{}}
	if len(codigos) == 0 {
		return e, nil
	}
	var err error
	if e.existentes, err = tx.LotesPorCodigo(ctx, h.doc.EstablecimientoID, codigos); err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(e.existentes))
	for _, id := range e.existentes {
		ids = append(ids, id)
	}
	if err := h.bloquearLotes(ctx, tx, ids, nil); err != nil {
		return nil, err
	}
	productos := make([]uuid.UUID, len(codigos))
	for i, c := range codigos {
		productos[i] = c.ProductoID
	}
	e.ordenes, err = tx.MayorOrden(ctx, h.doc.EstablecimientoID, unicos(productos))
	return e, err
}

// loteDeEntrada: el lote que ya tiene el código, o uno nuevo. Un lote conserva
// su vencimiento; sin él, toma vence (R626).
func (h *hoja) loteDeEntrada(e *entrada, producto uuid.UUID, codigo string, vence *dominio.Fecha) (*dominio.Lote, error) {
	clave := CodigoLote{ProductoID: producto, Codigo: strings.ToLower(codigo)}
	lote := e.creados[clave]
	if id, ok := e.existentes[CodigoLote{ProductoID: producto, Codigo: codigo}]; ok {
		lote = h.lotes[id]
	} else if lote == nil {
		var err error
		if lote, err = h.crearLote(producto, codigo, vence, e.ordenes[producto]); err != nil {
			return nil, err
		}
		e.creados[clave] = lote
	}
	if lote.FechaVencimiento == nil {
		lote.FechaVencimiento = vence
	}
	return lote, nil
}

// costosReposicion: el de cada unidad comprada; si se repite, el de su última
// línea. Las demás unidades del producto no cambian, ni la de una línea con
// costo 0 (bonificación, R628).
func costosReposicion(c Compra) []CostoReposicion {
	var out []CostoReposicion
	pos := map[uuid.UUID]int{}
	for _, l := range c.Lineas {
		if l.Costo == 0 {
			continue
		}
		i, ok := pos[l.UnidadID]
		if !ok {
			i = len(out)
			pos[l.UnidadID] = i
			out = append(out, CostoReposicion{})
		}
		out[i] = CostoReposicion{ProductoID: l.ProductoID, UnidadID: l.UnidadID, Costo: l.Costo}
	}
	return out
}

// RevertirCompra atiende IngresoMercaderiaRevertido: retira lo que ingresó esa
// recepción según el kardex, de sus mismos lotes y a su costo, solo si todo
// está disponible (L3, INV-R6). Si no, o si nunca ingresó, no aplica nada y
// publica ReversionIngresoRechazada: Compras espera una respuesta. El costo de
// reposición no vuelve atrás.
func (s *Servicio) RevertirCompra(ctx context.Context, tx Tx, ev EventoRecibido, c Compra) error {
	if ok, err := s.seControla(ctx, tx, ev, c.stock()); !ok {
		return err
	}
	docs, err := s.recepcion(ctx, tx, c)
	if err != nil {
		return err
	}
	if _, ya := docs[dominio.DocReversion]; ya {
		return nil // repetido
	}
	ingreso, ok := docs[dominio.DocCompra]
	if !ok {
		faltan := make([]LineaFaltanteVista, len(c.Lineas))
		for i, l := range c.Lineas {
			faltan[i] = faltante(l.LineaEvento, c.EstablecimientoID, 0)
		}
		return rechazarReversion(ctx, tx, ev, c, MotivoIngresoNoRegistrado, faltan)
	}
	ms, err := tx.MovimientosDe(ctx, ingreso, dominio.IngresoCompra)
	if err != nil {
		return err
	}
	doc, err := s.nuevoDocumento(dominio.DocReversion, "", ingreso.EstablecimientoID, "", nil)
	if err != nil {
		return err
	}
	doc.Referencia = c.referencia()
	var productos, lotes []uuid.UUID
	for _, m := range ms {
		if productos = append(productos, m.ProductoID); m.LoteID != nil {
			lotes = append(lotes, *m.LoteID)
		}
	}
	h, err := s.nuevaHoja(ctx, tx, doc, productos)
	if err != nil {
		return err
	}
	h.tipo = dominio.ReversionCompra
	if err := h.bloquear(ctx, tx, productos, nil, lotes, nil); err != nil {
		return err
	}
	if faltan := h.noDisponible(ms); len(faltan) > 0 {
		return rechazarReversion(ctx, tx, ev, c, MotivoStockInsuficiente, faltan)
	}
	for _, m := range ms {
		var lote *dominio.Lote
		if m.LoteID != nil {
			lote = h.lotes[*m.LoteID]
		}
		e := h.existencias[m.ProductoID]
		e.CostoPromedio = dominio.CostoPromedioSin(e.Fisico, e.CostoPromedio, m.Cantidad, m.Costo)
		if err := h.registrar(m.ProductoID, lote, -m.Cantidad, m.Costo, m.Origen); err != nil {
			return err
		}
	}
	_, err = h.guardar(ctx, tx)
	return err
}

// noDisponible: lo ingresado que ya no se puede retirar, por producto y lote.
func (h *hoja) noDisponible(ms []dominio.Movimiento) []LineaFaltanteVista {
	type clave struct{ producto, lote uuid.UUID }
	pedido := map[clave]dominio.Decimal{}
	var orden []clave
	for _, m := range ms {
		k := clave{producto: m.ProductoID}
		if m.LoteID != nil {
			k.lote = *m.LoteID
		}
		if _, ya := pedido[k]; !ya {
			orden = append(orden, k)
		}
		pedido[k] += m.Cantidad
	}
	var faltan []LineaFaltanteVista
	for _, k := range orden {
		// La suma de los lotes es la existencia: basta con mirar cada lote.
		hay := h.existencias[k.producto].Disponible()
		f := LineaFaltanteVista{ProductoID: k.producto, EstablecimientoID: h.doc.EstablecimientoID, Solicitado: pedido[k].String()}
		switch l := h.lotes[k.lote]; {
		case l != nil:
			hay = min(hay, l.Disponible())
			f.LoteID = &l.ID
		case h.productos[k.producto].ControlaLotes:
			hay = 0 // ingresó antes de trabajar con lotes: lo que hay es de otros ingresos
		}
		if hay < pedido[k] {
			f.Disponible = hay.String()
			faltan = append(faltan, f)
		}
	}
	return faltan
}

func rechazarReversion(ctx context.Context, tx Tx, ev EventoRecibido, c Compra, motivo string, faltan []LineaFaltanteVista) error {
	return tx.Publicar(ctx, Evento{
		Tipo: TipoReversionRechazada, Agregado: c.ID, Version: ev.Version, Data: RechazadaVista{CompraID: c.ID, Motivo: motivo, Lineas: faltan},
	})
}

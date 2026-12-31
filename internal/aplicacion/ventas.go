package aplicacion

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Saga de venta (H-INV-01, H-INV-02, ADR-011). Los casos de uso corren en la
// transacción del consumidor (inbox + efecto + outbox) o en la del job. Orden
// de los bloqueos: venta → reserva → existencias → lotes (INV-NF3).

// Venta: lo que Inventario usa de los eventos de Ventas.
type Venta struct {
	ID, EstablecimientoID uuid.UUID
	Comprobante           string // F001-00000412; solo al confirmar
	Lineas                []LineaEvento
}

// LineaEvento de una venta o de una compra: cantidad en su unidad y ya
// convertida a unidad base.
type LineaEvento struct {
	ID               string
	ProductoID       uuid.UUID
	UnidadID         uuid.UUID
	Cantidad, Factor dominio.Decimal
	Base             dominio.Decimal
}

func (l LineaEvento) origen() dominio.Origen {
	return dominio.Origen{UnidadID: l.UnidadID, Cantidad: l.Cantidad, Factor: l.Factor}
}

func (v Venta) productos() []uuid.UUID {
	ids := make([]uuid.UUID, len(v.Lineas))
	for i, l := range v.Lineas {
		ids[i] = l.ProductoID
	}
	return ids
}

// coincide: la reserva es de estas mismas líneas (producto, establecimiento y
// cantidad en unidad base).
func (v Venta) coincide(r dominio.Reserva) bool {
	type linea struct {
		producto, establecimiento uuid.UUID
		base                      dominio.Decimal
	}
	reservadas := make(map[string]linea, len(v.Lineas))
	for _, l := range r.Lineas { // una por lote
		reservadas[l.LineaID] = linea{l.ProductoID, l.EstablecimientoID, reservadas[l.LineaID].base + l.Cantidad}
	}
	for _, l := range v.Lineas {
		if reservadas[l.ID] != (linea{l.ProductoID, v.EstablecimientoID, l.Base}) {
			return false
		}
	}
	return len(reservadas) == len(v.Lineas)
}

// seControla: solo con el inventario ACTIVO se atienden ventas y compras. En otro
// estado el evento queda registrado como omitido, con el stock que habría
// cambiado (H-INV-09, R611, R616).
func (s *Servicio) seControla(ctx context.Context, tx Tx, ev EventoRecibido, o StockOmitido) (bool, error) {
	estado, err := tx.EstadoInventario(ctx)
	if err != nil || estado == Activo {
		return err == nil, err
	}
	return false, tx.OmitirEvento(ctx, ev, o)
}

// ReservarVenta atiende VentaPorConfirmar: reserva todas las líneas o ninguna.
// Repetido con la reserva vigente la vuelve a publicar; si venció (R607) o la
// venta cambió de líneas (R617), la reemplaza por otra.
func (s *Servicio) ReservarVenta(ctx context.Context, tx Tx, ev EventoRecibido, v Venta) error {
	if ok, err := s.seControla(ctx, tx, ev, StockOmitido{ReferenciaID: v.ID}); !ok {
		return err
	}
	r, err := tx.UltimaReserva(ctx, v.ID)
	if err != nil {
		return err
	}
	var previa *dominio.Reserva // vigente, pero ya no sirve: la reemplaza la nueva
	if r != nil {
		switch {
		case r.Estado == dominio.ReservaConsumida || r.Motivo == dominio.Anulada:
			return nil // atrasado: la venta ya se descontó o se anuló
		case r.Estado == dominio.ReservaVigente:
			ahora, err := tx.Ahora(ctx)
			if err != nil {
				return err
			}
			if r.ExpiraEn.After(ahora) && v.coincide(*r) {
				return tx.Publicar(ctx, eventoReservado(*r))
			}
			// Vencida y el job aún no la libera, o de otras líneas (R617).
			if previa, err = s.delEstablecimiento(ctx, tx, *r, v); err != nil {
				return err
			}
		}
	}
	h, err := s.hojaVenta(ctx, tx, dominio.Documento{EstablecimientoID: v.EstablecimientoID}, v, previa)
	if err != nil {
		return err
	}
	tocadas, lotesTocados := len(h.tocadas), len(h.lotesTocados)
	nueva := dominio.Reserva{VentaID: v.ID, Estado: dominio.ReservaVigente, CreadoEn: h.doc.CreadoEn, ExpiraEn: h.doc.CreadoEn.Add(s.reservaTTL)}
	if nueva.ID, err = s.id(); err != nil {
		return err
	}
	var faltan []LineaFaltanteVista
	for _, l := range v.Lineas {
		partes, hay := h.tomar(l)
		if hay < l.Base {
			faltan = append(faltan, faltante(l, v.EstablecimientoID, hay))
			continue
		}
		for _, p := range partes {
			lr := dominio.LineaReserva{LineaID: l.ID, ProductoID: l.ProductoID, EstablecimientoID: v.EstablecimientoID, Cantidad: p.Cantidad}
			if p.Lote != nil {
				lr.LoteID = &p.Lote.ID
			}
			h.reservar(l.ProductoID, p.Lote, p.Cantidad)
			nueva.Lineas = append(nueva.Lineas, lr)
		}
	}
	if len(faltan) > 0 { // se deshace lo tomado; solo queda soltar la previa
		for _, l := range nueva.Lineas {
			h.reservar(l.ProductoID, h.loteDe(l), -l.Cantidad)
		}
		h.tocadas, h.lotesTocados = h.tocadas[:tocadas], h.lotesTocados[:lotesTocados]
	} else if len(nueva.Lineas) > maxMovimientos { // su salida no cabría en un evento
		return dominio.Validacion("lineas", fmt.Sprintf("La venta toma más de %d lotes.", maxMovimientos))
	}
	existencias, lotes, err := h.guardarSaldos(ctx, tx)
	if err != nil {
		return err
	}
	var evs []Evento
	if previa != nil {
		ev, err := cerrarLiberada(ctx, tx, *previa, dominio.Expirada)
		if err != nil {
			return err
		}
		evs = append(evs, ev)
	}
	if len(faltan) > 0 {
		evs = append(evs, Evento{Tipo: TipoStockInsuficiente, Agregado: v.ID, Version: 1, Data: InsuficienteVista{VentaID: v.ID, Lineas: faltan}})
	} else {
		if err := tx.InsertarReserva(ctx, nueva); err != nil {
			return err
		}
		evs = append(evs, eventoReservado(nueva))
	}
	return publicar(ctx, tx, append(evs, h.eventosSaldos(existencias, lotes)...))
}

// ConfirmarVenta atiende VentaConfirmada: la reserva pasa a salida. Sin una
// vigente (venció, o Ventas confirmó sin reservar) descuenta del disponible
// actual lo que haya, y lo que falte queda registrado (R605, R608, R612);
// entonces devuelve descuadre = true. Si la reserva es de otras líneas, manda
// lo confirmado: la suelta y descuenta igual, contando con lo que retenía
// (R618).
func (s *Servicio) ConfirmarVenta(ctx context.Context, tx Tx, ev EventoRecibido, v Venta) (descuadre bool, err error) {
	if ok, err := s.seControla(ctx, tx, ev, StockOmitido{ReferenciaID: v.ID, EstablecimientoID: v.EstablecimientoID, Productos: unicos(v.productos())}); !ok {
		return false, err
	}
	r, err := tx.UltimaReserva(ctx, v.ID)
	if err != nil {
		return false, err
	}
	if r != nil && (r.Estado == dominio.ReservaConsumida || r.Motivo == dominio.Anulada) {
		return false, nil // repetido, o la anulación llegó antes
	}
	doc, err := s.nuevoDocumento(dominio.DocVenta, "", v.EstablecimientoID, "", nil)
	if err != nil {
		return false, err
	}
	doc.Referencia = &dominio.Referencia{Tipo: dominio.ReferenciaVenta, ID: v.ID.String(), Numero: v.Comprobante}

	var vigente *dominio.Reserva
	if r != nil && r.Estado == dominio.ReservaVigente {
		if vigente, err = s.delEstablecimiento(ctx, tx, *r, v); err != nil {
			return false, err
		}
	}
	var h *hoja
	var faltan []LineaFaltanteVista
	descontado := DescontadoVista{VentaID: v.ID, Lineas: []LineaDescontadaVista{}}
	if vigente != nil && v.coincide(*vigente) {
		h, err = s.consumir(ctx, tx, doc, v, *vigente, &descontado)
	} else {
		h, faltan, err = s.descontar(ctx, tx, doc, v, vigente, &descontado)
	}
	if err != nil {
		return false, err
	}
	if vigente != nil {
		descontado.ReservaID = &vigente.ID
		vigente.Estado = dominio.ReservaConsumida
		err = tx.CerrarReserva(ctx, *vigente)
	} else {
		// Deja constancia de que esta venta ya se descontó.
		err = s.cerrarVenta(ctx, tx, v.ID, dominio.ReservaConsumida, "", h.doc.CreadoEn)
	}
	if err != nil {
		return false, err
	}
	evs := []Evento{{Tipo: TipoStockDescontado, Agregado: v.ID, Version: 1, Data: descontado}}
	if len(faltan) > 0 {
		evs = append(evs, Evento{Tipo: TipoDescuadre, Agregado: v.ID, Version: 1, Data: InsuficienteVista{VentaID: v.ID, Lineas: faltan}})
	}
	if err := publicar(ctx, tx, evs); err != nil {
		return false, err
	}
	_, err = h.guardar(ctx, tx)
	return len(faltan) > 0, err
}

// consumir convierte las líneas de la reserva en salidas.
func (s *Servicio) consumir(ctx context.Context, tx Tx, doc dominio.Documento, v Venta, r dominio.Reserva, d *DescontadoVista) (*hoja, error) {
	h, err := s.hojaReserva(ctx, tx, doc, r)
	if err != nil {
		return nil, err
	}
	origenes := make(map[string]dominio.Origen, len(v.Lineas))
	for _, l := range v.Lineas {
		origenes[l.ID] = l.origen()
	}
	partes := map[string]int{}
	for _, l := range r.Lineas {
		partes[l.LineaID]++
	}
	for _, l := range r.Lineas {
		lote := h.loteDe(l)
		h.reservar(l.ProductoID, lote, -l.Cantidad)
		var origen *dominio.Origen
		if o, ok := origenes[l.LineaID]; ok {
			origen = &o
		}
		if err := h.vender(l.LineaID, l.ProductoID, dominio.Parte{Lote: lote, Cantidad: l.Cantidad}, origen, partes[l.LineaID] > 1, d); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// descontar sin una reserva de esas líneas: lo que haya disponible de cada
// una, con lo que suelta la previa (nil = no hay), y un FALTANTE_VENTA por lo
// que no.
func (s *Servicio) descontar(ctx context.Context, tx Tx, doc dominio.Documento, v Venta, previa *dominio.Reserva, d *DescontadoVista) (*hoja, []LineaFaltanteVista, error) {
	h, err := s.hojaVenta(ctx, tx, doc, v, previa)
	if err != nil {
		return nil, nil, err
	}
	var faltan []LineaFaltanteVista
	for _, l := range v.Lineas {
		partes, hay := h.tomar(l)
		repartida := len(partes) > 1 || hay < l.Base
		for _, p := range partes {
			if err := h.vender(l.ID, l.ProductoID, p, new(l.origen()), repartida, d); err != nil {
				return nil, nil, err
			}
		}
		if falta := l.Base - hay; falta > 0 {
			if err := h.faltar(l, falta); err != nil {
				return nil, nil, err
			}
			faltan = append(faltan, faltante(l, v.EstablecimientoID, hay))
		}
	}
	return h, faltan, nil
}

// AnularVenta atiende VentaAnulada: reingresa lo que la venta descontó, a sus
// mismos lotes y a su costo, según el kardex (R609, R610). Si aún estaba
// reservada, libera la reserva; si nunca se descontó, solo lo registra (R612).
func (s *Servicio) AnularVenta(ctx context.Context, tx Tx, ev EventoRecibido, venta uuid.UUID) error {
	estado, err := tx.EstadoInventario(ctx)
	if err != nil {
		return err
	}
	if estado != Activo { // el evento no dice qué vuelve al estante
		o, err := tx.StockDeVenta(ctx, venta)
		if err != nil {
			return err
		}
		return tx.OmitirEvento(ctx, ev, o)
	}
	r, err := tx.UltimaReserva(ctx, venta)
	if err != nil {
		return err
	}
	switch {
	case r != nil && r.Estado == dominio.ReservaConsumida:
		return s.reingresar(ctx, tx, ev, venta)
	case r != nil && r.Estado == dominio.ReservaVigente: // llegó antes que la confirmación
		return s.liberar(ctx, tx, *r, dominio.Anulada)
	case r != nil && r.Motivo == dominio.Anulada:
		return nil
	}
	if err := tx.OmitirEvento(ctx, ev, StockOmitido{ReferenciaID: venta}); err != nil {
		return err
	}
	ahora, err := tx.Ahora(ctx)
	if err != nil {
		return err
	}
	return s.cerrarVenta(ctx, tx, venta, dominio.ReservaLiberada, dominio.Anulada, ahora)
}

func (s *Servicio) reingresar(ctx context.Context, tx Tx, ev EventoRecibido, venta uuid.UUID) error {
	docs, err := tx.DocumentosDeVenta(ctx, venta)
	if err != nil {
		return err
	}
	if _, ya := docs[dominio.DocReversion]; ya {
		return nil
	}
	salida, ok := docs[dominio.DocVenta]
	if !ok {
		return fmt.Errorf("aplicacion: la venta %s figura descontada y no tiene documento", venta)
	}
	ms, err := tx.MovimientosDe(ctx, salida, dominio.SalidaVenta)
	if err != nil {
		return err
	}
	if len(ms) == 0 { // todo fue faltante: no hay nada que devolver
		return tx.OmitirEvento(ctx, ev, StockOmitido{ReferenciaID: venta})
	}
	doc, err := s.nuevoDocumento(dominio.DocReversion, "", salida.EstablecimientoID, "", nil)
	if err != nil {
		return err
	}
	doc.Referencia = salida.Referencia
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
	h.tipo = dominio.ReversionVenta
	if err := h.bloquear(ctx, tx, productos, nil, lotes, nil); err != nil {
		return err
	}
	for _, m := range ms {
		var lote *dominio.Lote
		if m.LoteID != nil {
			lote = h.lotes[*m.LoteID]
		}
		if err := h.mover(m.ProductoID, lote, -m.Cantidad, m.Costo, true, m.Origen); err != nil {
			return err
		}
	}
	_, err = h.guardar(ctx, tx)
	return err
}

// LiberarVencida libera una reserva que venció a esa hora sin confirmación
// (INV-R5). false si ya no estaba vigente o la tiene otra transacción. Corre
// con el módulo en cualquier estado: apagado, nadie más la liberaría.
func (s *Servicio) LiberarVencida(ctx context.Context, id uuid.UUID, hasta time.Time) (liberada bool, err error) {
	err = s.repo.EnTx(ctx, func(tx Tx) error {
		r, err := tx.ReservaVencida(ctx, id, hasta)
		if liberada = r != nil; err != nil || r == nil {
			return err
		}
		return s.liberar(ctx, tx, *r, dominio.Expirada)
	})
	return liberada && err == nil, err
}

// liberar devuelve al disponible lo de una reserva vigente, ya bloqueada.
func (s *Servicio) liberar(ctx context.Context, tx Tx, r dominio.Reserva, motivo dominio.MotivoLiberacion) error {
	h, err := s.hojaReserva(ctx, tx, dominio.Documento{}, r)
	if err != nil {
		return err
	}
	h.soltar(r)
	existencias, lotes, err := h.guardarSaldos(ctx, tx)
	if err != nil {
		return err
	}
	ev, err := cerrarLiberada(ctx, tx, r, motivo)
	if err != nil {
		return err
	}
	return publicar(ctx, tx, append([]Evento{ev}, h.eventosSaldos(existencias, lotes)...))
}

// cerrarLiberada pasa la reserva a LIBERADA y devuelve su evento.
func cerrarLiberada(ctx context.Context, tx Tx, r dominio.Reserva, motivo dominio.MotivoLiberacion) (Evento, error) {
	r.Estado, r.Motivo = dominio.ReservaLiberada, motivo
	return Evento{Tipo: TipoReservaLiberada, Agregado: r.ID, Version: 2,
		Data: LiberadaVista{VentaID: r.VentaID, ReservaID: r.ID, Motivo: string(motivo)}}, tx.CerrarReserva(ctx, r)
}

// delEstablecimiento devuelve la reserva vigente si es del establecimiento de
// la venta: así se suelta en la misma hoja, con un solo orden de bloqueo
// (INV-NF3). Si es de otro, cuyas existencias son otras, la libera aparte y
// devuelve nil.
func (s *Servicio) delEstablecimiento(ctx context.Context, tx Tx, r dominio.Reserva, v Venta) (*dominio.Reserva, error) {
	for _, l := range r.Lineas {
		if l.EstablecimientoID != v.EstablecimientoID {
			return nil, s.liberar(ctx, tx, r, dominio.Expirada)
		}
	}
	return &r, nil
}

// cerrarVenta deja el estado final de una venta que no tenía reserva vigente
// (ver dominio.Reserva).
func (s *Servicio) cerrarVenta(ctx context.Context, tx Tx, venta uuid.UUID, estado dominio.EstadoReserva, motivo dominio.MotivoLiberacion, ahora time.Time) error {
	id, err := s.id()
	if err != nil {
		return err
	}
	return tx.InsertarReserva(ctx, dominio.Reserva{ID: id, VentaID: venta, Estado: estado, Motivo: motivo, ExpiraEn: ahora, CreadoEn: ahora})
}

// hojaVenta bloquea las existencias de la venta y los lotes de donde puede
// salir, y suelta lo que retenía su reserva previa (nil = no hay), que se
// bloquea a la vez. Un producto que aún no está en la réplica es un error que
// se reintenta: sin él no se sabe si trabaja con lotes.
func (s *Servicio) hojaVenta(ctx context.Context, tx Tx, doc dominio.Documento, v Venta, previa *dominio.Reserva) (*hoja, error) {
	productos := v.productos()
	var lotes []uuid.UUID
	if previa != nil {
		ps, ls := deReserva(*previa)
		productos, lotes = append(productos, ps...), ls
	}
	h, err := s.nuevaHoja(ctx, tx, doc, productos)
	if err != nil {
		return nil, err
	}
	h.tipo = dominio.SalidaVenta
	var elegir []uuid.UUID
	for _, l := range v.Lineas {
		p, ok := h.productos[l.ProductoID]
		if !ok {
			return nil, fmt.Errorf("aplicacion: el producto %s de la venta %s no está en la réplica", l.ProductoID, v.ID)
		}
		if p.ControlaLotes {
			elegir = append(elegir, p.ID)
		}
	}
	if err := h.bloquear(ctx, tx, productos, nil, lotes, elegir); err != nil {
		return nil, err
	}
	if previa != nil {
		h.soltar(*previa)
	}
	return h, nil
}

// hojaReserva bloquea las existencias y los lotes de una reserva.
func (s *Servicio) hojaReserva(ctx context.Context, tx Tx, doc dominio.Documento, r dominio.Reserva) (*hoja, error) {
	if len(r.Lineas) > 0 {
		doc.EstablecimientoID = r.Lineas[0].EstablecimientoID // el mismo en todas: es el de la venta
	}
	productos, lotes := deReserva(r)
	h, err := s.nuevaHoja(ctx, tx, doc, productos)
	if err != nil {
		return nil, err
	}
	h.tipo = dominio.SalidaVenta
	return h, h.bloquear(ctx, tx, productos, nil, lotes, nil)
}

// deReserva: los productos y los lotes de sus líneas.
func deReserva(r dominio.Reserva) (productos, lotes []uuid.UUID) {
	for _, l := range r.Lineas {
		if productos = append(productos, l.ProductoID); l.LoteID != nil {
			lotes = append(lotes, *l.LoteID)
		}
	}
	return productos, lotes
}

// soltar devuelve al disponible lo de una reserva vigente.
func (h *hoja) soltar(r dominio.Reserva) {
	for _, l := range r.Lineas {
		h.reservar(l.ProductoID, h.loteDe(l), -l.Cantidad)
	}
}

// loteDe la línea de una reserva: la FK asegura que existe.
func (h *hoja) loteDe(l dominio.LineaReserva) *dominio.Lote {
	if l.LoteID == nil {
		return nil
	}
	return h.lotes[*l.LoteID]
}

// tomar elige de dónde sale una línea, sin aplicarlo: hay es lo que se puede
// tomar, hasta lo pedido. Cada línea ve lo que dejaron las anteriores.
func (h *hoja) tomar(l LineaEvento) (partes []dominio.Parte, hay dominio.Decimal) {
	hay = min(l.Base, h.existencias[l.ProductoID].Disponible())
	if h.productos[l.ProductoID].ControlaLotes {
		partes, falta := dominio.Repartir(h.lotesDe(l.ProductoID), hay, h.hoy)
		return partes, hay - falta
	}
	if hay == 0 {
		return nil, 0
	}
	return []dominio.Parte{{Cantidad: hay}}, hay
}

// vender aplica la salida de una parte de la línea. repartida: el movimiento
// no cubre toda la línea y lleva su porción de la cantidad de origen.
func (h *hoja) vender(linea string, producto uuid.UUID, p dominio.Parte, origen *dominio.Origen, repartida bool, d *DescontadoVista) error {
	if origen != nil && repartida {
		o, err := origen.Parcial(p.Cantidad)
		if err != nil {
			return err
		}
		origen = &o
	}
	if err := h.mover(producto, p.Lote, -p.Cantidad, nil, false, origen); err != nil {
		return err
	}
	m := h.doc.Movimientos[len(h.doc.Movimientos)-1]
	d.Lineas = append(d.Lineas, LineaDescontadaVista{
		LineaID: linea, ProductoID: producto, EstablecimientoID: m.EstablecimientoID, LoteID: m.LoteID,
		CantidadBase: p.Cantidad.String(), CostoUnitario: texto(m.Costo),
	})
	return nil
}

// faltar registra lo vendido que no había. No toca la existencia (R608).
func (h *hoja) faltar(l LineaEvento, falta dominio.Decimal) error {
	id, err := h.s.id()
	if err != nil {
		return err
	}
	o, err := l.origen().Parcial(falta)
	if err != nil {
		return err
	}
	e := h.existencias[l.ProductoID]
	h.doc.Movimientos = append(h.doc.Movimientos, dominio.Movimiento{
		ID: id, Tipo: dominio.FaltanteVenta, ProductoID: l.ProductoID, EstablecimientoID: h.doc.EstablecimientoID,
		Cantidad: -falta, Saldo: e.Fisico, Costo: e.CostoPromedio, PromedioResultante: e.CostoPromedio, Origen: &o,
		FechaNegocio: h.hoy, RegistradoEn: h.doc.CreadoEn,
	})
	return nil
}

func faltante(l LineaEvento, establecimiento uuid.UUID, hay dominio.Decimal) LineaFaltanteVista {
	return LineaFaltanteVista{LineaID: l.ID, ProductoID: l.ProductoID, EstablecimientoID: establecimiento, Solicitado: l.Base.String(), Disponible: hay.String()}
}

func eventoReservado(r dominio.Reserva) Evento {
	v := ReservadoVista{VentaID: r.VentaID, ReservaID: r.ID, ExpiraEn: r.ExpiraEn.UTC()}
	totales := map[string]dominio.Decimal{}
	pos := map[string]int{}
	for _, l := range r.Lineas {
		i, ok := pos[l.LineaID]
		if !ok {
			i = len(v.Lineas)
			pos[l.LineaID] = i
			v.Lineas = append(v.Lineas, LineaReservadaVista{LineaID: l.LineaID, ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID, Lotes: []LoteReservadoVista{}})
		}
		totales[l.LineaID] += l.Cantidad
		v.Lineas[i].CantidadBase = totales[l.LineaID].String()
		if l.LoteID != nil {
			v.Lineas[i].Lotes = append(v.Lineas[i].Lotes, LoteReservadoVista{LoteID: *l.LoteID, CantidadBase: l.Cantidad.String()})
		}
	}
	return Evento{Tipo: TipoStockReservado, Agregado: r.ID, Version: 1, Data: v}
}

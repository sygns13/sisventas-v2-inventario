package aplicacion

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// DatosMovimiento = MovimientoDatos del contrato.
type DatosMovimiento struct {
	Tipo              dominio.TipoDocumento // Retiro o IngresoLibre
	EstablecimientoID uuid.UUID
	MotivoCodigo      string
	Motivo            *string
	Lineas            []LineaMovimiento
}

// LineaMovimiento: cantidad en la unidad indicada; el costo, por esa unidad.
type LineaMovimiento struct {
	ProductoID, ProductoUnidadID uuid.UUID
	Cantidad                     string
	LoteID                       *uuid.UUID
	LoteNuevo                    *dominio.DatosLote
	CostoUnitario                *string
}

// lineaMov: línea con sus valores ya interpretados.
type lineaMov struct {
	LineaMovimiento
	cantidad, base dominio.Decimal
	costo          *dominio.Decimal // por unidad base, después de resolver la unidad
	codigo         string           // de LoteNuevo
	vence          *dominio.Fecha
	origen         dominio.Origen
}

// RegistrarMovimiento aplica POST /movimientos (H-INV-04): un retiro o un
// ingreso libre de varios productos, atómico.
func (s *Servicio) RegistrarMovimiento(ctx context.Context, actor string, d DatosMovimiento) (dominio.Documento, error) {
	motivo, lineas, err := validarMovimiento(d)
	if err != nil {
		return dominio.Documento{}, err
	}
	var res dominio.Documento
	err = s.enTx(ctx, func(tx Tx, estado EstadoInventario) error {
		if err := exigirAsignados(ctx, tx, actor, d.EstablecimientoID); err != nil {
			return err
		}
		doc, err := s.nuevoDocumento(d.Tipo, actor, d.EstablecimientoID, d.MotivoCodigo, motivo)
		if err != nil {
			return err
		}
		// Copia: EnTx puede repetir la función.
		ls := append([]lineaMov(nil), lineas...)
		var productos, lotes, elegir []uuid.UUID
		var codigos []CodigoLote
		for _, l := range ls {
			productos = append(productos, l.ProductoID)
		}
		h, err := s.abrirHoja(ctx, tx, doc, productos)
		if err != nil {
			return err
		}
		for i := range ls {
			l := &ls[i]
			h.resolver(i, l)
			switch {
			case l.LoteID != nil:
				lotes = append(lotes, *l.LoteID)
			case l.LoteNuevo != nil:
				codigos = append(codigos, CodigoLote{ProductoID: l.ProductoID, Codigo: l.codigo})
			case h.productos[l.ProductoID].ControlaLotes:
				elegir = append(elegir, l.ProductoID)
			}
		}
		if err := h.errs.Err(); err != nil {
			return err
		}
		if d.Tipo == dominio.Retiro {
			err = h.bloquear(ctx, tx, productos, nil, lotes, elegir)
		} else {
			err = h.bloquear(ctx, tx, productos, productos, lotes, nil)
		}
		if err != nil {
			return err
		}
		if d.Tipo == dominio.Retiro {
			err = h.retirar(ls)
		} else {
			err = h.ingresar(ctx, tx, ls, codigos)
		}
		if err != nil {
			return err
		}
		if res, err = h.guardar(ctx, tx); err == nil && estado == Inicializando && d.MotivoCodigo == dominio.MotivoStockInicial {
			err = h.marcarInicial(ctx, tx)
		}
		return err
	})
	return res, err
}

// validarMovimiento: lo que no necesita la BD.
func validarMovimiento(d DatosMovimiento) (motivo *string, lineas []lineaMov, err error) {
	errs := dominio.Errores{}
	if d.Tipo != dominio.Retiro && d.Tipo != dominio.IngresoLibre {
		return nil, nil, dominio.Validacion("tipo", "Debe ser RETIRO o INGRESO_LIBRE.")
	}
	motivo = dominio.ValidarMotivo(errs, d.Tipo, d.MotivoCodigo, d.Motivo)
	if validarLineas(errs, len(d.Lineas)); len(d.Lineas) > maxLineas {
		return nil, nil, errs.Err()
	}
	for i, l := range d.Lineas {
		m := leerLinea(errs, i, l)
		if d.Tipo == dominio.Retiro {
			if l.LoteNuevo != nil {
				errs.Agregar(campoLinea(i, "loteNuevo"), "Solo en un ingreso.")
			}
			if l.CostoUnitario != nil {
				errs.Agregar(campoLinea(i, "costoUnitario"), "Solo en un ingreso.")
			}
			lineas = append(lineas, m)
			continue
		}
		if l.LoteNuevo != nil {
			if l.LoteID != nil {
				errs.Agregar(campoLinea(i, "loteNuevo"), "Indique loteId o loteNuevo, no ambos.")
			}
			m.codigo, m.vence = dominio.ValidarLote(errs, campoLinea(i, "loteNuevo."), *l.LoteNuevo)
		}
		if l.CostoUnitario != nil {
			c, err := dominio.ParseDecimal(*l.CostoUnitario)
			if err != nil {
				errs.Agregar(campoLinea(i, "costoUnitario"), "Debe ser un número mayor o igual que 0, con hasta 12 enteros y 6 decimales.")
			}
			m.costo = &c
		}
		lineas = append(lineas, m)
	}
	return motivo, lineas, errs.Err()
}

// leerLinea interpreta la cantidad.
func leerLinea(errs dominio.Errores, i int, l LineaMovimiento) lineaMov {
	c, err := dominio.ParseDecimal(l.Cantidad)
	if err != nil || c == 0 {
		errs.Agregar(campoLinea(i, "cantidad"), "Debe ser un número mayor que 0, con hasta 12 enteros y 6 decimales.")
	}
	return lineaMov{LineaMovimiento: l, cantidad: c}
}

// resolver ubica el producto y la unidad de la línea, convierte a unidad base
// y comprueba si le corresponde un lote.
func (h *hoja) resolver(i int, l *lineaMov) {
	p, ok := h.productos[l.ProductoID]
	if !ok {
		h.errs.Agregar(campoLinea(i, "productoId"), msgNoExisteProducto)
		return
	}
	u, ok := p.Unidad(l.ProductoUnidadID)
	if !ok {
		h.errs.Agregar(campoLinea(i, "productoUnidadId"), msgNoExisteUnidad)
		return
	}
	l.base = h.aBase(campoLinea(i, "cantidad"), l.cantidad, u.Factor)
	l.origen = dominio.Origen{UnidadID: u.ID, Cantidad: l.cantidad, Factor: u.Factor}
	if l.costo != nil {
		c, err := l.costo.Entre(u.Factor)
		if err != nil {
			h.errs.Agregar(campoLinea(i, "costoUnitario"), "El costo por unidad base supera el máximo admitido.")
		}
		l.costo = &c
	}
	switch {
	case !p.ControlaLotes:
		if l.LoteID != nil {
			h.errs.Agregar(campoLinea(i, "loteId"), msgSinLotes)
		}
		if l.LoteNuevo != nil {
			h.errs.Agregar(campoLinea(i, "loteNuevo"), msgSinLotes)
		}
	case l.LoteID != nil || l.LoteNuevo != nil:
	case h.doc.Tipo == dominio.IngresoLibre:
		h.errs.Agregar(campoLinea(i, "loteId"), "El producto trabaja con lotes: indique loteId o loteNuevo.")
	case h.doc.MotivoCodigo == dominio.MotivoVencimiento:
		// La elección automática excluye los vencidos: sacaría los buenos.
		h.errs.Agregar(campoLinea(i, "loteId"), "Indique el lote que se retira por vencimiento.")
	}
}

// retirar aplica las salidas de las líneas, en orden.
func (h *hoja) retirar(ls []lineaMov) error {
	for i, l := range ls {
		if err := h.retirarLinea(i, l); err != nil {
			return err
		}
	}
	return nil
}

// retirarLinea valida contra el disponible (L3, INV-R6) y aplica la salida. Cada
// línea ve lo que dejaron las anteriores.
func (h *hoja) retirarLinea(i int, l lineaMov) error {
	p := h.productos[l.ProductoID]
	disponible := h.existencias[p.ID].Disponible()
	partes := []dominio.Parte{{Cantidad: l.base}}
	switch {
	case l.LoteID != nil:
		lote := h.lote(i, *l.LoteID, p.ID)
		if lote == nil {
			return nil
		}
		if lote.Vencido(h.hoy) && h.doc.MotivoCodigo != dominio.MotivoVencimiento {
			h.errs.Agregar(campoLinea(i, "loteId"), "El lote está vencido: solo se retira con el motivo VENCIMIENTO.")
			return nil
		}
		partes[0].Lote = lote
		disponible = min(disponible, lote.Disponible())
	case p.ControlaLotes:
		var falta dominio.Decimal
		partes, falta = dominio.Repartir(h.lotesDe(p.ID), l.base, h.hoy)
		if falta > 0 {
			disponible = min(disponible, l.base-falta)
		}
	}
	if l.base > disponible {
		msg := fmt.Sprintf("Solo hay %s disponibles.", strings.TrimSpace(disponible.String()+" "+p.Base().Abreviatura))
		if p.ControlaLotes && l.LoteID == nil {
			msg = strings.TrimSuffix(msg, ".") + " en lotes sin vencer."
		}
		h.errs.Agregar(campoLinea(i, "disponible"), msg)
		return nil
	}
	for _, parte := range partes {
		origen := l.origen
		if len(partes) > 1 {
			var err error
			if origen, err = origen.Parcial(parte.Cantidad); err != nil {
				return err
			}
		}
		if err := h.mover(p.ID, parte.Lote, -parte.Cantidad, nil, false, &origen); err != nil {
			return err
		}
	}
	return nil
}

// ingresar aplica las entradas y crea los lotes nuevos (H-INV-07).
func (h *hoja) ingresar(ctx context.Context, tx Tx, ls []lineaMov, codigos []CodigoLote) error {
	var ordenes map[uuid.UUID]int
	var enUso map[CodigoLote]bool
	if len(codigos) > 0 {
		productos := make([]uuid.UUID, len(codigos))
		for i, c := range codigos {
			productos[i] = c.ProductoID
		}
		var err error
		if ordenes, err = tx.MayorOrden(ctx, h.doc.EstablecimientoID, unicos(productos)); err != nil {
			return err
		}
		if enUso, err = tx.CodigosLoteEnUso(ctx, h.doc.EstablecimientoID, codigos, uuid.Nil); err != nil {
			return err
		}
	}
	deEste := map[CodigoLote]bool{} // en minúsculas
	for i, l := range ls {
		var lote *dominio.Lote
		switch {
		case l.LoteID != nil:
			if lote = h.lote(i, *l.LoteID, l.ProductoID); lote == nil {
				continue
			}
		case l.LoteNuevo != nil:
			clave := CodigoLote{ProductoID: l.ProductoID, Codigo: strings.ToLower(l.codigo)}
			if deEste[clave] || enUso[CodigoLote{ProductoID: l.ProductoID, Codigo: l.codigo}] {
				h.errs.Agregar(campoLinea(i, "loteNuevo.codigo"), MsgCodigoLoteDuplicado)
				continue
			}
			deEste[clave] = true
			var err error
			if lote, err = h.crearLote(l.ProductoID, l.codigo, l.vence, ordenes[l.ProductoID]); err != nil {
				return err
			}
		}
		if err := h.mover(l.ProductoID, lote, l.base, l.costo, true, &l.origen); err != nil {
			if !errors.Is(err, dominio.ErrRango) {
				return err
			}
			h.errs.Agregar(campoLinea(i, "cantidad"), msgRango)
		}
	}
	return nil
}

// crearLote en la hoja, sin existencias: las suma su ingreso. orden es el
// mayor de los activos: a igual orden rige FEFO (R598).
func (h *hoja) crearLote(producto uuid.UUID, codigo string, vence *dominio.Fecha, orden int) (*dominio.Lote, error) {
	id, err := h.s.id()
	if err != nil {
		return nil, err
	}
	l := &dominio.Lote{
		ID: id, ProductoID: producto, EstablecimientoID: h.doc.EstablecimientoID, Codigo: codigo,
		FechaIngreso: h.hoy, FechaVencimiento: vence, Orden: max(orden, 1), Activo: true,
	}
	h.lotes[id], h.nuevos[id] = l, true
	return l, nil
}

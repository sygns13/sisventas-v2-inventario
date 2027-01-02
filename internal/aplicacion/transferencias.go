package aplicacion

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// DatosTransferencia = TransferenciaDatos del contrato. Las líneas no llevan
// LoteNuevo ni CostoUnitario.
type DatosTransferencia struct {
	OrigenID, DestinoID uuid.UUID
	Motivo              *string
	Lineas              []LineaMovimiento
	ConGuia             bool
	Traslado            *dominio.DatosTraslado // obligatorio con guía
}

// RegistrarTransferencia aplica POST /transferencias (H-INV-06): salida del
// origen e ingreso en el destino en una sola transacción, sin estado "en
// tránsito". Admite establecimientos inactivos (R175). El origen tiene que ser
// del usuario; el destino, cualquiera de la empresa (H-INV-11).
func (s *Servicio) RegistrarTransferencia(ctx context.Context, actor string, d DatosTransferencia) (dominio.Documento, error) {
	motivo, lineas, guia, err := validarTransferencia(d)
	if err != nil {
		return dominio.Documento{}, err
	}
	var res dominio.Documento
	err = s.enTx(ctx, func(tx Tx, _ EstadoInventario) error {
		if err := exigirAsignados(ctx, tx, actor, d.OrigenID); err != nil {
			return err
		}
		doc, err := s.nuevoDocumento(dominio.Transferencia, actor, d.OrigenID, "", motivo)
		if err != nil {
			return err
		}
		doc.DestinoID, doc.Guia = &d.DestinoID, guia
		// Copia: EnTx puede repetir la función.
		ls := append([]lineaMov(nil), lineas...)
		productos := make([]uuid.UUID, len(ls))
		for i, l := range ls {
			productos[i] = l.ProductoID
		}
		origen, err := s.nuevaHoja(ctx, tx, doc, productos)
		if err != nil {
			return err
		}
		origen.tipo = dominio.TransferenciaSalida
		puntos, err := origen.puntos(ctx, tx)
		if err != nil {
			return err
		}
		var lotes, elegir []uuid.UUID
		for i := range ls {
			l := &ls[i]
			origen.resolver(i, l)
			if l.LoteID != nil {
				lotes = append(lotes, *l.LoteID)
			} else if origen.productos[l.ProductoID].ControlaLotes {
				elegir = append(elegir, l.ProductoID)
			}
		}
		if err := origen.errs.Err(); err != nil {
			return err
		}
		destino, err := origen.bloquearTransferencia(ctx, tx, productos, lotes, elegir)
		if err != nil {
			return err
		}
		if guia != nil && dominio.Fecha(guia.Traslado.FechaInicio) < origen.hoy {
			origen.errs.Agregar("guia.datosTraslado.fechaInicio", "No puede ser anterior a hoy: la guía se emite antes del traslado.")
		}
		lineaDe := make([]int, 0, len(ls)) // la línea de cada salida
		for i, l := range ls {
			if err := origen.retirarLinea(i, l); err != nil {
				return err
			}
			for len(lineaDe) < len(origen.doc.Movimientos) {
				lineaDe = append(lineaDe, i)
			}
		}
		if err := origen.errs.Err(); err != nil {
			return err
		}
		if err := destino.recibir(ctx, tx, origen, lineaDe); err != nil {
			return err
		}
		doc = origen.doc
		doc.Movimientos = append(doc.Movimientos, destino.doc.Movimientos...)
		if res, err = guardarDocumento(ctx, tx, doc, origen.errs, origen, destino); err != nil {
			return err
		}
		return tx.Publicar(ctx, Evento{
			Tipo: TipoTransferenciaRegistrada, Agregado: doc.ID, Version: 1, Data: origen.vistaTransferencia(puntos, ls, lineaDe),
		})
	})
	return res, err
}

// validarTransferencia: lo que no necesita la BD.
func validarTransferencia(d DatosTransferencia) (motivo *string, lineas []lineaMov, guia *dominio.Guia, err error) {
	errs := dominio.Errores{}
	if d.OrigenID == d.DestinoID {
		errs.Agregar("destinoId", "Debe ser distinto del origen.")
	}
	motivo = dominio.ValidarTextoMotivo(errs, d.Motivo)
	switch {
	case d.ConGuia && d.Traslado == nil:
		errs.Agregar("guia.datosTraslado", "Es obligatorio para emitir la guía de remisión.")
	case d.ConGuia:
		guia = &dominio.Guia{Estado: dominio.GuiaPendiente, Traslado: dominio.ValidarTraslado(errs, "guia.datosTraslado.", *d.Traslado)}
	case d.Traslado != nil:
		errs.Agregar("guia.datosTraslado", "Solo si se requiere la guía de remisión.")
	}
	if validarLineas(errs, len(d.Lineas)); len(d.Lineas) > maxLineas {
		return nil, nil, nil, errs.Err()
	}
	for i, l := range d.Lineas {
		lineas = append(lineas, leerLinea(errs, i, l))
	}
	return motivo, lineas, guia, errs.Err()
}

// puntos: el origen y el destino, que pueden estar inactivos; con guía, además
// comprueba que la empresa facture electrónicamente.
func (h *hoja) puntos(ctx context.Context, tx Tx) (map[uuid.UUID]Establecimiento, error) {
	es, err := tx.Establecimientos(ctx, []uuid.UUID{h.doc.EstablecimientoID, *h.doc.DestinoID})
	if err != nil {
		return nil, err
	}
	for campo, id := range map[string]uuid.UUID{"origenId": h.doc.EstablecimientoID, "destinoId": *h.doc.DestinoID} {
		if _, ok := es[id]; !ok {
			h.errs.Agregar(campo, "El establecimiento no existe.")
		}
	}
	if h.doc.Guia == nil {
		return es, nil
	}
	activa, err := tx.FacturacionActiva(ctx)
	if err == nil && !activa {
		h.errs.Agregar("guia.requerida", "La empresa no tiene activada la facturación electrónica: registre la transferencia sin guía.")
	}
	return es, err
}

// bloquearTransferencia toma las existencias de los dos establecimientos y los
// lotes del origen, y devuelve la hoja del destino, que comparte los productos
// y los errores. Los establecimientos van siempre en el mismo orden: dos
// transferencias cruzadas no se bloquean entre sí (INV-NF3).
func (h *hoja) bloquearTransferencia(ctx context.Context, tx Tx, productos, lotes, elegir []uuid.UUID) (*hoja, error) {
	doc := h.doc
	doc.EstablecimientoID = *h.doc.DestinoID
	destino := hojaDe(h.s, doc, dominio.TransferenciaIngreso, h.productos, h.errs)
	salida := func() error { return h.bloquearExistencias(ctx, tx, productos, nil) }
	ingreso := func() error { return destino.bloquearExistencias(ctx, tx, productos, productos) }
	pasos := []func() error{salida, ingreso}
	if bytes.Compare(doc.EstablecimientoID[:], h.doc.EstablecimientoID[:]) < 0 {
		pasos = []func() error{ingreso, salida}
	}
	for _, paso := range pasos {
		if err := paso(); err != nil {
			return nil, err
		}
	}
	if err := h.bloquearLotes(ctx, tx, lotes, elegir); err != nil {
		return nil, err
	}
	if err := h.fijarHora(ctx, tx); err != nil {
		return nil, err
	}
	destino.doc.CreadoEn, destino.hoy = h.doc.CreadoEn, h.hoy
	return destino, nil
}

// recibir ingresa en el destino cada salida del origen: a su costo (sin costo
// conocido, al promedio del destino) y al lote del mismo código, con su
// vencimiento.
func (h *hoja) recibir(ctx context.Context, tx Tx, origen *hoja, lineaDe []int) error {
	var codigos []CodigoLote
	for _, m := range origen.doc.Movimientos {
		if m.LoteID != nil {
			codigos = append(codigos, CodigoLote{ProductoID: m.ProductoID, Codigo: origen.lotes[*m.LoteID].Codigo})
		}
	}
	entrada, err := h.abrirEntrada(ctx, tx, codigos)
	if err != nil {
		return err
	}
	for k, m := range origen.doc.Movimientos {
		var lote *dominio.Lote
		if m.LoteID != nil {
			de := origen.lotes[*m.LoteID]
			if lote, err = h.loteDeEntrada(entrada, m.ProductoID, de.Codigo, de.FechaVencimiento); err != nil {
				return err
			}
			if v := lote.FechaVencimiento; v != nil && de.FechaVencimiento != nil && *v != *de.FechaVencimiento {
				h.errs.Agregar(campoLinea(lineaDe[k], "loteId"),
					fmt.Sprintf("El lote %s ya existe en el destino y vence el %s, no el %s: corrija uno de los dos.", de.Codigo, *v, *de.FechaVencimiento))
				continue
			}
		}
		if err := h.mover(m.ProductoID, lote, -m.Cantidad, m.Costo, true, m.Origen); err != nil {
			if !errors.Is(err, dominio.ErrRango) {
				return err
			}
			h.errs.Agregar(campoLinea(lineaDe[k], "cantidad"), msgRango)
		}
	}
	return nil
}

// vistaTransferencia arma el evento desde la hoja del origen. Una línea que
// salió de varios lotes va entera: partida, la guía diría "0.416667 cajas".
func (h *hoja) vistaTransferencia(puntos map[uuid.UUID]Establecimiento, ls []lineaMov, lineaDe []int) TransferenciaVista {
	v := TransferenciaVista{
		TransferenciaID: h.doc.ID, Origen: vistaPunto(puntos[h.doc.EstablecimientoID]), Destino: vistaPunto(puntos[*h.doc.DestinoID]),
		Lineas: make([]LineaTransferidaVista, len(ls)),
	}
	for i, l := range ls {
		p := h.productos[l.ProductoID]
		u, _ := p.Unidad(l.ProductoUnidadID)
		v.Lineas[i] = LineaTransferidaVista{
			ProductoID: p.ID, Codigo: p.Codigo, Descripcion: p.Nombre, UnidadSunat: u.CodigoSunat, Cantidad: l.cantidad.String(), CantidadBase: l.base.String(),
		}
	}
	partes := make([]int, len(ls))
	for k, m := range h.doc.Movimientos {
		i := lineaDe[k]
		if partes[i]++; partes[i] == 1 {
			v.Lineas[i].LoteID = m.LoteID
		} else {
			v.Lineas[i].LoteID = nil
		}
	}
	if g := h.doc.Guia; g != nil {
		v.RequiereGuia, v.MotivoTraslado, v.DatosTraslado = true, dominio.MotivoTraslado, &g.Traslado
	}
	return v
}

// GuiaEmitida: lo que Facturación informa de la guía de una transferencia.
// Version es la de la guía.
type GuiaEmitida struct {
	ID, TransferenciaID uuid.UUID
	Serie               string
	Numero              int
	Estado              dominio.EstadoGuia
	Version             int64
}

// ActualizarGuia atiende GuiaRemisionEmitida y GuiaRemisionEstadoCambiado:
// guarda el número y el estado. No mira el estado del módulo: no toca el
// stock. Un rechazo no revierte la transferencia.
func (s *Servicio) ActualizarGuia(ctx context.Context, tx Tx, g GuiaEmitida) error {
	guia, err := tx.GuiaParaActualizar(ctx, g.TransferenciaID)
	switch {
	case errors.Is(err, dominio.ErrNoEncontrado): // la transferencia se guarda antes de pedir la guía
		return dominio.Validacion("origenId", "No es una transferencia con guía de remisión.")
	case err != nil:
		return err
	case guia.ID != nil && *guia.ID != g.ID:
		return dominio.Validacion("guiaId", "La transferencia ya tiene otra guía de remisión.")
	case g.Version <= guia.Version:
		return nil // repetido o viejo
	}
	guia.ID, guia.Estado, guia.Serie, guia.Numero, guia.Version = &g.ID, g.Estado, g.Serie, g.Numero, g.Version
	return tx.GuardarGuia(ctx, g.TransferenciaID, guia)
}

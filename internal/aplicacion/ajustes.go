package aplicacion

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// DatosAjuste = AjusteDatos del contrato.
type DatosAjuste struct {
	EstablecimientoID uuid.UUID
	Inicial           bool
	MotivoCodigo      string
	Motivo            *string
	Lineas            []LineaConteo
}

// LineaConteo: lo contado de un producto, o de un lote si los controla.
type LineaConteo struct {
	ProductoID       uuid.UUID
	ProductoUnidadID *uuid.UUID // nil = unidad base
	LoteID           *uuid.UUID
	CantidadContada  string
}

// RegistrarAjuste aplica POST /ajustes (H-INV-05): registra la diferencia
// entre lo contado y el físico. Una línea sin diferencia no genera movimiento.
func (s *Servicio) RegistrarAjuste(ctx context.Context, actor string, d DatosAjuste) (dominio.Documento, error) {
	motivo, contadas, err := validarAjuste(d)
	if err != nil {
		return dominio.Documento{}, err
	}
	var res dominio.Documento
	err = s.enTx(ctx, func(tx Tx, estado EstadoInventario) error {
		if err := exigirAsignados(ctx, tx, actor, d.EstablecimientoID); err != nil {
			return err
		}
		if d.Inicial && estado != Inicializando {
			return dominio.Validacion("inicial", "Solo mientras el inventario está en conteo inicial.")
		}
		doc, err := s.nuevoDocumento(dominio.Ajuste, actor, d.EstablecimientoID, d.MotivoCodigo, motivo)
		if err != nil {
			return err
		}
		doc.EsConteoInicial = d.Inicial
		productos := make([]uuid.UUID, len(d.Lineas))
		for i, l := range d.Lineas {
			productos[i] = l.ProductoID
		}
		h, err := s.abrirHoja(ctx, tx, doc, productos)
		if err != nil {
			return err
		}
		bases := make([]dominio.Decimal, len(d.Lineas))
		var crear, lotes []uuid.UUID
		for i, l := range d.Lineas {
			if bases[i] = h.resolverConteo(i, l, contadas[i]); bases[i] > 0 {
				crear = append(crear, l.ProductoID)
			}
			if l.LoteID != nil {
				lotes = append(lotes, *l.LoteID)
			}
		}
		if err := h.errs.Err(); err != nil {
			return err
		}
		if err := h.bloquear(ctx, tx, productos, crear, lotes, nil); err != nil {
			return err
		}
		for i, l := range d.Lineas {
			if err := h.ajustar(i, l, bases[i]); err != nil {
				return err
			}
		}
		if res, err = h.guardar(ctx, tx); err != nil || !d.Inicial {
			return err
		}
		// También lo que se contó sin diferencia, que no deja movimiento (R604).
		contados := make([]Contado, len(d.Lineas))
		for i, l := range d.Lineas {
			contados[i] = Contado{ProductoID: l.ProductoID, LoteID: l.LoteID}
		}
		return tx.GuardarLineasConteo(ctx, d.EstablecimientoID, contados, h.doc.CreadoEn)
	})
	return res, err
}

func validarAjuste(d DatosAjuste) (motivo *string, contadas []dominio.Decimal, err error) {
	errs := dominio.Errores{}
	motivo = dominio.ValidarMotivo(errs, dominio.Ajuste, d.MotivoCodigo, d.Motivo)
	if validarLineas(errs, len(d.Lineas)); len(d.Lineas) > maxLineas {
		return nil, nil, errs.Err()
	}
	type clave struct{ producto, lote uuid.UUID }
	vistas := map[clave]bool{}
	for i, l := range d.Lineas {
		c, err := dominio.ParseDecimal(l.CantidadContada) // rechaza los negativos (R274)
		if err != nil {
			errs.Agregar(campoLinea(i, "cantidadContada"), "Debe ser un número mayor o igual que 0, con hasta 12 enteros y 6 decimales.")
		}
		contadas = append(contadas, c)
		k := clave{producto: l.ProductoID}
		if l.LoteID != nil {
			k.lote = *l.LoteID
		}
		if vistas[k] {
			errs.Agregar(campoLinea(i, "productoId"), "Ya se contó en otra línea.")
		}
		vistas[k] = true
	}
	return motivo, contadas, errs.Err()
}

// resolverConteo ubica el producto y la unidad, y devuelve lo contado en
// unidad base.
func (h *hoja) resolverConteo(i int, l LineaConteo, contada dominio.Decimal) dominio.Decimal {
	p, ok := h.productos[l.ProductoID]
	if !ok {
		h.errs.Agregar(campoLinea(i, "productoId"), msgNoExisteProducto)
		return 0
	}
	switch {
	case p.ControlaLotes && l.LoteID == nil:
		h.errs.Agregar(campoLinea(i, "loteId"), "El producto trabaja con lotes: cuente por lote.")
	case !p.ControlaLotes && l.LoteID != nil:
		h.errs.Agregar(campoLinea(i, "loteId"), msgSinLotes)
	}
	u := p.Base()
	if l.ProductoUnidadID != nil {
		if u, ok = p.Unidad(*l.ProductoUnidadID); !ok {
			h.errs.Agregar(campoLinea(i, "productoUnidadId"), msgNoExisteUnidad)
			return 0
		}
	}
	return h.aBase(campoLinea(i, "cantidadContada"), contada, u.Factor)
}

// ajustar lleva el físico a lo contado. Contar menos que lo reservado se
// rechaza: dejaría una venta en curso sin stock (INV-R6). La existencia de un
// producto con lotes es la suma de sus lotes: basta mirar el lote.
func (h *hoja) ajustar(i int, l LineaConteo, contada dominio.Decimal) error {
	e := h.existencias[l.ProductoID]
	fisico, reservado := e.Fisico, e.Reservado
	var lote *dominio.Lote
	if l.LoteID != nil {
		if lote = h.lote(i, *l.LoteID, l.ProductoID); lote == nil {
			return nil
		}
		fisico, reservado = lote.Fisico, lote.Reservado
	}
	dif := contada - fisico
	if contada < reservado {
		h.errs.Agregar(campoLinea(i, "cantidadContada"),
			fmt.Sprintf("Hay %s unidades reservadas por ventas en curso; reintente en unos segundos.", reservado))
		return nil
	}
	if dif == 0 {
		return nil
	}
	if err := h.mover(l.ProductoID, lote, dif, nil, false, nil); err != nil {
		if !errors.Is(err, dominio.ErrRango) {
			return err
		}
		h.errs.Agregar(campoLinea(i, "cantidadContada"), msgRango)
	}
	return nil
}

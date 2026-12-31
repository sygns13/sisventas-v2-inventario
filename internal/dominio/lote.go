package dominio

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

const maxCodigoLote = 60

// Lote de un producto en un establecimiento, en unidad base.
type Lote struct {
	ID, ProductoID, EstablecimientoID uuid.UUID
	Codigo                            string
	FechaIngreso                      Fecha
	FechaVencimiento                  *Fecha // siempre opcional (R595)
	Fisico, Reservado                 Decimal
	Orden                             int
	Activo                            bool
	Version                           int
}

// Disponible = físico − reservado.
func (l Lote) Disponible() Decimal { return l.Fisico - l.Reservado }

// Vencido: venció antes de hoy (fecha de Lima, H-INV-07). El mismo día aún sale.
func (l Lote) Vencido(hoy Fecha) bool {
	return l.FechaVencimiento != nil && *l.FechaVencimiento < hoy
}

// SituacionLote según su vencimiento (H-INV-07).
type SituacionLote string

// Situaciones de un lote. Sin fecha de vencimiento está vigente.
const (
	LoteVigente   SituacionLote = "VIGENTE"
	LotePorVencer SituacionLote = "POR_VENCER"
	LoteVencido   SituacionLote = "VENCIDO"
)

// Situacion a esa fecha; dias: con cuántos de anticipación está por vencer.
func (l Lote) Situacion(hoy Fecha, dias int) SituacionLote {
	switch {
	case l.Vencido(hoy):
		return LoteVencido
	case l.FechaVencimiento != nil && *l.FechaVencimiento <= hoy.MasDias(dias):
		return LotePorVencer
	}
	return LoteVigente
}

// DatosLote: lo editable de un lote.
type DatosLote struct {
	Codigo           string
	FechaVencimiento *string
}

// ValidarLote valida los datos; prefijo es la ruta del campo ("" o
// "lineas[0].loteNuevo."). Devuelve el código recortado y el vencimiento.
func ValidarLote(errs Errores, prefijo string, d DatosLote) (codigo string, vence *Fecha) {
	codigo = strings.TrimSpace(d.Codigo)
	if codigo == "" {
		errs.Agregar(prefijo+"codigo", "Es obligatorio.")
	} else {
		validarTexto(errs, prefijo+"codigo", codigo, maxCodigoLote, unicode.IsControl)
	}
	if d.FechaVencimiento != nil {
		f, err := ParseFecha(*d.FechaVencimiento)
		if err != nil {
			errs.Agregar(prefijo+"fechaVencimiento", "No es una fecha válida (AAAA-MM-DD).")
		} else {
			vence = &f
		}
	}
	return codigo, vence
}

// Modificar cambia el código y el vencimiento; cambio es false si ya los tenía.
func (l Lote) Modificar(codigo string, vence *Fecha) (nuevo Lote, cambio bool) {
	igual := (l.FechaVencimiento == nil) == (vence == nil) && (vence == nil || *l.FechaVencimiento == *vence)
	if l.Codigo == codigo && igual {
		return l, false
	}
	l.Codigo, l.FechaVencimiento = codigo, vence
	l.Version++
	return l, true
}

// Parte de una salida que toma un lote.
type Parte struct {
	Lote     *Lote
	Cantidad Decimal
}

// Repartir elige los lotes de una salida sin lote indicado (R275): orden
// manual y, a igual orden, el que vence antes; sin inactivos ni vencidos.
// falta > 0 si no alcanzan.
func Repartir(lotes []*Lote, cantidad Decimal, hoy Fecha) (partes []Parte, falta Decimal) {
	elegibles := make([]*Lote, 0, len(lotes))
	for _, l := range lotes {
		if l.Activo && l.Disponible() > 0 && !l.Vencido(hoy) {
			elegibles = append(elegibles, l)
		}
	}
	slices.SortFunc(elegibles, func(a, b *Lote) int {
		return cmp.Or(cmp.Compare(a.Orden, b.Orden), compararVencimiento(a.FechaVencimiento, b.FechaVencimiento),
			cmp.Compare(a.ID.String(), b.ID.String()))
	})
	for _, l := range elegibles {
		if cantidad == 0 {
			break
		}
		q := min(l.Disponible(), cantidad)
		partes = append(partes, Parte{Lote: l, Cantidad: q})
		cantidad -= q
	}
	return partes, cantidad
}

// compararVencimiento: sin vencimiento, al final.
func compararVencimiento(a, b *Fecha) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return cmp.Compare(*a, *b)
}

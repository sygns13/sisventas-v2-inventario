package dominio

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TipoDocumento de movimiento.
type TipoDocumento string

// Documentos que registra un usuario (TRANSFERENCIA llega en T6) y los que
// origina una venta o una compra.
const (
	Retiro       TipoDocumento = "RETIRO"
	IngresoLibre TipoDocumento = "INGRESO_LIBRE"
	Ajuste       TipoDocumento = "AJUSTE"
	DocVenta     TipoDocumento = "VENTA"
	DocCompra    TipoDocumento = "COMPRA"
	DocReversion TipoDocumento = "REVERSION"
)

const (
	// MotivoVencimiento: el único con el que sale un lote vencido (INV-R4).
	MotivoVencimiento = "VENCIMIENTO"
	// MotivoOtro exige el texto libre.
	MotivoOtro = "OTRO"

	maxMotivo = 300
)

// motivos: catálogo por tipo de documento (R597; enum del OpenAPI).
var motivos = map[TipoDocumento][]string{
	Retiro:       {"MERMA", MotivoVencimiento, "CONSUMO_INTERNO", "DONACION", "PERDIDA", MotivoOtro},
	IngresoLibre: {"STOCK_INICIAL", "DEVOLUCION", "BONIFICACION", MotivoOtro},
	Ajuste:       {"CONTEO", "CORRECCION", MotivoOtro},
}

// ValidarMotivo comprueba el código y el texto libre (L6) y devuelve el texto
// recortado; vacío = no informado.
func ValidarMotivo(errs Errores, tipo TipoDocumento, codigo string, texto *string) *string {
	if !slices.Contains(motivos[tipo], codigo) {
		errs.Agregar("motivoCodigo", "No es un motivo válido: use "+strings.Join(motivos[tipo], ", ")+".")
	}
	if texto != nil {
		if t := strings.TrimSpace(*texto); t != "" {
			validarTexto(errs, "motivo", t, maxMotivo, func(r rune) bool {
				return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
			})
			return &t
		}
	}
	if codigo == MotivoOtro {
		errs.Agregar("motivo", "Es obligatorio con el motivo OTRO.")
	}
	return nil
}

// validarTexto: largo y caracteres (PostgreSQL no guarda U+0000).
func validarTexto(errs Errores, campo, v string, maxRunas int, prohibido func(rune) bool) {
	switch {
	case utf8.RuneCountInString(v) > maxRunas:
		errs.Agregar(campo, "Supera el máximo de caracteres.")
	case strings.ContainsFunc(v, prohibido):
		errs.Agregar(campo, "Tiene caracteres no permitidos.")
	}
}

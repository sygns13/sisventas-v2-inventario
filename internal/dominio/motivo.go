package dominio

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TipoDocumento de movimiento.
type TipoDocumento string

// Documentos que registra un usuario y los que origina una venta o una compra.
const (
	Retiro        TipoDocumento = "RETIRO"
	IngresoLibre  TipoDocumento = "INGRESO_LIBRE"
	Ajuste        TipoDocumento = "AJUSTE"
	Transferencia TipoDocumento = "TRANSFERENCIA"
	DocVenta      TipoDocumento = "VENTA"
	DocCompra     TipoDocumento = "COMPRA"
	DocReversion  TipoDocumento = "REVERSION"
)

const (
	// MotivoVencimiento: el único con el que sale un lote vencido (INV-R4).
	MotivoVencimiento = "VENCIMIENTO"
	// MotivoStockInicial: carga inicial; donde no había nada, vale como conteo
	// inicial (H-INV-09).
	MotivoStockInicial = "STOCK_INICIAL"
	// MotivoOtro exige el texto libre.
	MotivoOtro = "OTRO"

	maxMotivo = 300
)

// motivos: catálogo por tipo de documento (R597; enum del OpenAPI).
var motivos = map[TipoDocumento][]string{
	Retiro:       {"MERMA", MotivoVencimiento, "CONSUMO_INTERNO", "DONACION", "PERDIDA", MotivoOtro},
	IngresoLibre: {MotivoStockInicial, "DEVOLUCION", "BONIFICACION", MotivoOtro},
	Ajuste:       {"CONTEO", "CORRECCION", MotivoOtro},
}

// ValidarMotivo comprueba el código y el texto libre (L6) y devuelve el texto
// recortado; vacío = no informado.
func ValidarMotivo(errs Errores, tipo TipoDocumento, codigo string, texto *string) *string {
	if !slices.Contains(motivos[tipo], codigo) {
		errs.Agregar("motivoCodigo", "No es un motivo válido: use "+strings.Join(motivos[tipo], ", ")+".")
	}
	t := ValidarTextoMotivo(errs, texto)
	if t == nil && codigo == MotivoOtro {
		errs.Agregar("motivo", "Es obligatorio con el motivo OTRO.")
	}
	return t
}

// ValidarTextoMotivo comprueba solo el texto libre (una transferencia no lleva
// código).
func ValidarTextoMotivo(errs Errores, texto *string) *string {
	if texto == nil {
		return nil
	}
	t := strings.TrimSpace(*texto)
	if t == "" {
		return nil
	}
	validarTexto(errs, "motivo", t, maxMotivo, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	})
	return &t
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

package dominio

import (
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// Decimal con hasta 12 enteros y 6 decimales (numeric(18,6), ADR-013),
// guardado en millonésimas: exacto, sin double. Negativo solo en la cantidad
// de un movimiento.
type Decimal int64

const (
	// EscalaDecimal: decimales de Decimal.
	EscalaDecimal = 6
	// MaxDecimal: el mayor valor de numeric(18,6).
	MaxDecimal Decimal = 999_999_999_999_999_999

	unidad = 1_000_000
)

var (
	// ErrDecimal: el texto no cumple el formato Decimal del contrato.
	ErrDecimal = errors.New("decimal inválido")
	// ErrRango: el resultado no cabe en numeric(18,6).
	ErrRango = errors.New("decimal fuera de rango")
)

var reDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})(\.[0-9]{1,6})?$`)

// ParseDecimal lee el formato Decimal del contrato, ≥ 0 ("10", "0.5").
func ParseDecimal(s string) (Decimal, error) {
	if !reDecimal.MatchString(s) {
		return 0, ErrDecimal
	}
	entero, frac, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(entero+frac+strings.Repeat("0", EscalaDecimal-len(frac)), 10, 64)
	if err != nil {
		return 0, ErrDecimal
	}
	return Decimal(n), nil
}

// String: forma canónica, sin ceros a la derecha ("10", "-0.5").
func (d Decimal) String() string {
	signo := ""
	if d < 0 {
		signo, d = "-", -d
	}
	s := strconv.FormatInt(int64(d), 10)
	if len(s) <= EscalaDecimal {
		s = strings.Repeat("0", EscalaDecimal+1-len(s)) + s
	}
	corte := len(s) - EscalaDecimal
	if frac := strings.TrimRight(s[corte:], "0"); frac != "" {
		return signo + s[:corte] + "." + frac
	}
	return signo + s[:corte]
}

// Mas suma dos cantidades ≥ 0.
func (d Decimal) Mas(o Decimal) (Decimal, error) {
	if s := d + o; s <= MaxDecimal { // dos valores ≤ MaxDecimal no desbordan int64
		return s, nil
	}
	return 0, ErrRango
}

// Por multiplica (≥ 0), con redondeo HALF_UP a 6 decimales.
func (d Decimal) Por(o Decimal) (Decimal, error) {
	return cociente(producto(d, o), big.NewInt(unidad))
}

// Entre divide (≥ 0 entre > 0), con redondeo HALF_UP a 6 decimales.
func (d Decimal) Entre(o Decimal) (Decimal, error) {
	return cociente(producto(d, unidad), big.NewInt(int64(o)))
}

func producto(a, b Decimal) *big.Int {
	return new(big.Int).Mul(big.NewInt(int64(a)), big.NewInt(int64(b)))
}

// cociente num/den, HALF_UP (num ≥ 0, den > 0).
func cociente(num, den *big.Int) (Decimal, error) {
	if den.Sign() <= 0 {
		return 0, ErrRango
	}
	n := new(big.Int).Add(new(big.Int).Lsh(num, 1), den) // (2·num + den) / (2·den)
	n.Quo(n, new(big.Int).Lsh(den, 1))
	if !n.IsInt64() || Decimal(n.Int64()) > MaxDecimal {
		return 0, ErrRango
	}
	return Decimal(n.Int64()), nil
}

// CostoPromedio ponderado después de un ingreso (R596). fisico y promedio son
// los de antes. Un ingreso sin costo entra al promedio vigente y no lo cambia;
// si no había promedio, el costo del ingreso pasa a serlo (R599).
func CostoPromedio(fisico Decimal, promedio *Decimal, cantidad Decimal, costo *Decimal) (*Decimal, error) {
	if costo == nil {
		return promedio, nil
	}
	if promedio == nil || fisico == 0 {
		return costo, nil
	}
	num := producto(fisico, *promedio)
	num.Add(num, producto(cantidad, *costo))
	c, err := cociente(num, new(big.Int).Add(big.NewInt(int64(fisico)), big.NewInt(int64(cantidad))))
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CostoPromedioSin deshace un ingreso: el promedio de lo que queda al quitar
// cantidad a su costo original. fisico y promedio son los de antes. Si no
// queda nada, o lo que queda valdría menos de 0 porque parte de ese ingreso ya
// salió a otro promedio, el promedio no cambia.
func CostoPromedioSin(fisico Decimal, promedio *Decimal, cantidad Decimal, costo *Decimal) *Decimal {
	if costo == nil || promedio == nil || cantidad >= fisico {
		return promedio
	}
	num := producto(fisico, *promedio)
	if num.Sub(num, producto(cantidad, *costo)); num.Sign() < 0 {
		return promedio
	}
	c, err := cociente(num, big.NewInt(int64(fisico-cantidad)))
	if err != nil {
		return promedio
	}
	return &c
}

package dominio

import (
	"errors"
	"time"
)

// Fecha de negocio, ISO 8601 (YYYY-MM-DD). Se compara como texto.
type Fecha string

// ErrFecha: el texto no es una fecha válida.
var ErrFecha = errors.New("fecha inválida")

// lima: UTC−5 todo el año (ADR-012). Fija, para no depender de tzdata.
var lima = time.FixedZone("America/Lima", -5*60*60)

// ParseFecha lee YYYY-MM-DD desde el año 1900.
func ParseFecha(s string) (Fecha, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil || t.Year() < 1900 {
		return "", ErrFecha
	}
	return Fecha(s), nil
}

// FechaLima: fecha de negocio de un instante (INV-R8).
func FechaLima(t time.Time) Fecha { return Fecha(t.In(lima).Format(time.DateOnly)) }

// Inicio: el instante en que empieza el día, en Lima.
func (f Fecha) Inicio() time.Time {
	t, _ := time.ParseInLocation(time.DateOnly, string(f), lima)
	return t.UTC()
}

// MasDias suma días de calendario.
func (f Fecha) MasDias(n int) Fecha {
	t, _ := time.Parse(time.DateOnly, string(f))
	return Fecha(t.AddDate(0, 0, n).Format(time.DateOnly))
}

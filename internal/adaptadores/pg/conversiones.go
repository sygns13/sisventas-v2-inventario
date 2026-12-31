package pg

import (
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

func texto(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// oNulo: NULL si es vacío.
func oNulo(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

func deUUID(u pgtype.UUID) *uuid.UUID {
	if !u.Valid {
		return nil
	}
	return new(uuid.UUID(u.Bytes))
}

func aUUID(u *uuid.UUID) pgtype.UUID {
	if u == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *u, Valid: true}
}

func aTexto(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return texto(*s)
}

func decimal(d *dominio.Decimal) *string {
	if d == nil {
		return nil
	}
	return new(d.String())
}

// deNumeric convierte sin pasar por float (ADR-013). Error si el valor no
// cabe en dominio.Decimal (las columnas son numeric con 6 decimales).
func deNumeric(n pgtype.Numeric) (*dominio.Decimal, error) {
	if !n.Valid {
		return nil, nil
	}
	exp := n.Exp + dominio.EscalaDecimal
	if n.NaN || n.InfinityModifier != pgtype.Finite || n.Int == nil || exp < 0 {
		return nil, fmt.Errorf("pg: numeric fuera de rango (exp %d)", n.Exp)
	}
	v := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)
	if v.Mul(v, n.Int); !v.IsInt64() {
		return nil, fmt.Errorf("pg: numeric fuera de rango: %s", v)
	}
	return new(dominio.Decimal(v.Int64())), nil
}

// numerics convierte columnas NOT NULL.
func numerics(ns ...pgtype.Numeric) ([]dominio.Decimal, error) {
	out := make([]dominio.Decimal, 0, len(ns))
	for _, n := range ns {
		d, err := deNumeric(n)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, fmt.Errorf("pg: numeric nulo")
		}
		out = append(out, *d)
	}
	return out, nil
}

func deFecha(d pgtype.Date) *dominio.Fecha {
	if !d.Valid {
		return nil
	}
	return new(dominio.Fecha(d.Time.Format(time.DateOnly)))
}

func aFecha(f dominio.Fecha) (pgtype.Date, error) {
	t, err := time.Parse(time.DateOnly, string(f))
	return pgtype.Date{Time: t, Valid: err == nil}, err
}

// Filas que viajan como jsonb (jsonb_to_recordset): un viaje por tabla.

type filaLote struct {
	ID                uuid.UUID      `json:"id"`
	ProductoID        uuid.UUID      `json:"producto_id"`
	EstablecimientoID uuid.UUID      `json:"establecimiento_id"`
	Codigo            string         `json:"codigo"`
	FechaIngreso      dominio.Fecha  `json:"fecha_ingreso"`
	FechaVencimiento  *dominio.Fecha `json:"fecha_vencimiento"`
	Fisico            string         `json:"fisico"`
	Reservado         string         `json:"reservado"`
	Orden             int            `json:"orden"`
	Activo            bool           `json:"activo"`
	Version           int            `json:"version"`
}

type filaExistencia struct {
	ProductoID        uuid.UUID `json:"producto_id"`
	EstablecimientoID uuid.UUID `json:"establecimiento_id"`
	Fisico            string    `json:"fisico"`
	Reservado         string    `json:"reservado"`
	CostoPromedio     *string   `json:"costo_promedio"`
	Version           int64     `json:"version"`
}

type filaLineaReserva struct {
	LineaID           string     `json:"linea_id"`
	ProductoID        uuid.UUID  `json:"producto_id"`
	EstablecimientoID uuid.UUID  `json:"establecimiento_id"`
	LoteID            *uuid.UUID `json:"lote_id"`
	Cantidad          string     `json:"cantidad_base"`
}

type filaCosto struct {
	ProductoID       uuid.UUID `json:"producto_id"`
	ProductoUnidadID uuid.UUID `json:"producto_unidad_id"`
	Costo            string    `json:"costo"`
}

type filaMovimiento struct {
	ID                uuid.UUID  `json:"id"`
	Tipo              string     `json:"tipo"`
	ProductoID        uuid.UUID  `json:"producto_id"`
	EstablecimientoID uuid.UUID  `json:"establecimiento_id"`
	LoteID            *uuid.UUID `json:"lote_id"`
	Cantidad          string     `json:"cantidad_base"`
	Saldo             string     `json:"saldo_base"`
	Costo             *string    `json:"costo_unitario"`
	Promedio          *string    `json:"costo_promedio_resultante"`
	UnidadOrigenID    *uuid.UUID `json:"unidad_origen_id"`
	CantidadOrigen    *string    `json:"cantidad_origen"`
	Factor            *string    `json:"factor"`
}

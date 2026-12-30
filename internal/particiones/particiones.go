// Package particiones crea por adelantado las particiones mensuales del
// kardex (07-inventario design §2).
package particiones

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
)

// Config del job (prefijo SV).
type Config struct {
	Intervalo time.Duration `env:"JOB_PARTICIONES_INTERVALO" default:"24h"`
	// Meses por adelantado, además del actual.
	Meses int `env:"JOB_PARTICIONES_MESES" default:"3"`
}

// Validar: entre 1 y 12 meses (la función de la BD no crea más allá).
func (c Config) Validar() error {
	if c.Intervalo <= 0 || c.Meses < 1 || c.Meses > 12 {
		return fmt.Errorf("particiones: intervalo %s y meses %d: se espera intervalo > 0 y de 1 a 12 meses", c.Intervalo, c.Meses)
	}
	return nil
}

// Asegurar crea las particiones que falten desde el mes de ahora (UTC) hasta
// meses después; devuelve cuántas creó. Un mes que falla no impide los demás.
func Asegurar(ctx context.Context, pool *pgxpool.Pool, ahora time.Time, meses int) (int, error) {
	q := sqlc.New(pool)
	ahora = ahora.UTC()
	creadas := 0
	var errs []error
	for i := range meses + 1 {
		mes := time.Date(ahora.Year(), ahora.Month()+time.Month(i), 1, 0, 0, 0, 0, time.UTC)
		creada, err := q.CrearParticionMovimientos(ctx, pgtype.Date{Time: mes, Valid: true})
		if err != nil {
			errs = append(errs, fmt.Errorf("partición %s: %w", mes.Format("2006-01"), err))
		} else if creada {
			creadas++
		}
	}
	return creadas, errors.Join(errs...)
}

// Correr llama a Asegurar al empezar y cada intervalo, hasta que ctx termine.
// Un fallo se registra y se reintenta en la siguiente vuelta: hay meses de
// margen y la partición DEFAULT recibe lo que no tenga la suya. Es segura con
// varias instancias (la función de la BD toma un candado).
func Correr(ctx context.Context, pool *pgxpool.Pool, cfg Config) error {
	t := time.NewTicker(cfg.Intervalo)
	defer t.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		n, err := Asegurar(cctx, pool, time.Now(), cfg.Meses)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "particiones del kardex", slog.Any("error", err))
		}
		if n > 0 {
			slog.InfoContext(ctx, "particiones del kardex creadas", slog.Int("cantidad", n))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

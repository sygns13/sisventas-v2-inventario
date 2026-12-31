// Package expiracion libera las reservas cuya venta no se confirmó a tiempo
// (INV-R5, 07-inventario design §3).
package expiracion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
)

// Config de las reservas y su job (prefijo SV; design §7).
type Config struct {
	// TTL de una reserva sin confirmar.
	TTL time.Duration `env:"RESERVA_TTL" default:"2m"`
	// Cada cuánto se buscan vencidas.
	Cada time.Duration `env:"JOB_EXPIRACION_CADA" default:"10s"`
}

// Validar: ambos positivos.
func (c Config) Validar() error {
	if c.TTL <= 0 || c.Cada <= 0 {
		return fmt.Errorf("expiracion: SV_RESERVA_TTL %s y SV_JOB_EXPIRACION_CADA %s deben ser mayores que 0", c.TTL, c.Cada)
	}
	return nil
}

// Reservas lee las de todas las empresas.
type Reservas interface {
	ReservasVencidas(ctx context.Context, hasta time.Time, maximo int32) ([]pg.ReservaVencida, error)
	ReservasVigentes(ctx context.Context) (int64, error)
}

// Liberador libera una en la transacción de la empresa del contexto.
type Liberador interface {
	LiberarVencida(ctx context.Context, id uuid.UUID, hasta time.Time) (bool, error)
}

// maxPorVuelta acota una vuelta; lo que quede sale en la siguiente.
const maxPorVuelta = 1000

// inventario_reservas_expiradas_total e inventario_reservas_vigentes.
var (
	medidor       = otel.Meter("github.com/sygns13/sisventas-v2-inventario/expiracion")
	mExpiradas, _ = medidor.Int64Counter("inventario.reservas.expiradas", metric.WithDescription("Reservas liberadas sin confirmación (INV-R5)"))
	mVigentes, _  = medidor.Int64Gauge("inventario.reservas.vigentes", metric.WithDescription("Reservas vigentes, de todas las empresas"))
)

// Liberar las reservas que vencían a esa hora, una transacción por reserva;
// devuelve cuántas liberó. Una que falla no impide las demás. Es segura con
// varias instancias (SKIP LOCKED).
func Liberar(ctx context.Context, r Reservas, l Liberador, hasta time.Time) (int, error) {
	vencidas, err := r.ReservasVencidas(ctx, hasta, maxPorVuelta)
	if err != nil {
		return 0, err
	}
	liberadas := 0
	var errs []error
	for _, v := range vencidas {
		if ctx.Err() != nil {
			return liberadas, errors.Join(append(errs, ctx.Err())...)
		}
		ok, err := l.LiberarVencida(tenant.With(ctx, v.TenantID), v.ID, hasta)
		if err != nil {
			errs = append(errs, fmt.Errorf("reserva %s: %w", v.ID, err))
		} else if ok {
			liberadas++
			mExpiradas.Add(ctx, 1)
		}
	}
	return liberadas, errors.Join(errs...)
}

// Correr llama a Liberar cada cfg.Cada hasta que ctx termine. Un fallo se
// registra y se reintenta en la siguiente vuelta.
func Correr(ctx context.Context, r Reservas, l Liberador, cfg Config) error {
	mExpiradas.Add(ctx, 0)
	t := time.NewTicker(cfg.Cada)
	defer t.Stop()
	for {
		vuelta(ctx, r, l)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func vuelta(ctx context.Context, r Reservas, l Liberador) {
	vctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	n, err := Liberar(vctx, r, l, time.Now())
	if n > 0 {
		slog.InfoContext(ctx, "reservas expiradas", slog.Int("cantidad", n))
	}
	vigentes, errVigentes := r.ReservasVigentes(vctx)
	if errVigentes == nil {
		mVigentes.Record(ctx, vigentes)
	}
	if err := errors.Join(err, errVigentes); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "expiración de reservas", slog.Any("error", err))
	}
}

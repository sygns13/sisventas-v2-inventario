package expiracion

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
)

type falso struct {
	vencidas []pg.ReservaVencida
	mala     uuid.UUID // su liberación falla
	tomada   uuid.UUID // la tiene otra instancia
	err      error
	vueltas  atomic.Int32
	t        *testing.T
}

func (f *falso) ReservasVencidas(context.Context, time.Time, int32) ([]pg.ReservaVencida, error) {
	f.vueltas.Add(1)
	return f.vencidas, f.err
}

func (f *falso) ReservasVigentes(context.Context) (int64, error) { return 0, f.err }

func (f *falso) LiberarVencida(ctx context.Context, id uuid.UUID, _ time.Time) (bool, error) {
	for _, v := range f.vencidas {
		if tid, _ := tenant.From(ctx); v.ID == id && v.TenantID != tid {
			f.t.Errorf("reserva %s liberada como la empresa %s", id, tid)
		}
	}
	if id == f.mala {
		return false, errors.New("falla")
	}
	return id != f.tomada, nil
}

func TestLiberar(t *testing.T) {
	f := &falso{t: t}
	for range 4 {
		f.vencidas = append(f.vencidas, pg.ReservaVencida{TenantID: uuid.New(), ID: uuid.New()})
	}
	f.mala, f.tomada = f.vencidas[0].ID, f.vencidas[1].ID
	if n, err := Liberar(t.Context(), f, f, time.Now()); n != 2 || err == nil {
		t.Errorf("una que falla no impide las demás: liberó %d, err=%v", n, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if n, err := Liberar(ctx, f, f, time.Now()); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelado: liberó %d, err=%v", n, err)
	}
	f.err = errors.New("sin BD")
	if _, err := Liberar(t.Context(), f, f, time.Now()); !errors.Is(err, f.err) {
		t.Errorf("err=%v", err)
	}
}

// Corre al empezar y cada intervalo, también tras un fallo, hasta que el
// contexto termine.
func TestCorrer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &falso{t: t, err: errors.New("sin BD")}
		ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
		defer cancel()
		if err := Correr(ctx, f, f, Config{TTL: time.Minute, Cada: 10 * time.Second}); err != nil {
			t.Error(err)
		}
		if n := f.vueltas.Load(); n != 4 {
			t.Errorf("%d vueltas en 35 s, se esperaban 4", n)
		}
	})
}

func TestConfig_Validar(t *testing.T) {
	if err := (Config{TTL: 2 * time.Minute, Cada: 10 * time.Second}).Validar(); err != nil {
		t.Error(err)
	}
	for _, c := range []Config{{}, {TTL: time.Minute}, {Cada: time.Second}, {TTL: -1, Cada: 1}} {
		if c.Validar() == nil {
			t.Errorf("%+v se aceptó", c)
		}
	}
}

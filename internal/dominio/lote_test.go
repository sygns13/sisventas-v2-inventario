package dominio

import (
	"testing"
	"time"
)

func TestSituacion(t *testing.T) {
	const hoy Fecha = "2026-12-31"
	for vence, want := range map[Fecha]SituacionLote{
		"2026-12-30": LoteVencido, "2026-12-31": LotePorVencer, "2027-01-30": LotePorVencer, "2027-01-31": LoteVigente,
	} {
		if got := (Lote{FechaVencimiento: &vence}).Situacion(hoy, 30); got != want {
			t.Errorf("vence %s: %s, se esperaba %s", vence, got, want)
		}
	}
	if got := (Lote{}).Situacion(hoy, 30); got != LoteVigente {
		t.Errorf("sin vencimiento: %s", got)
	}
}

// El día de Lima empieza a las 05:00 UTC (INV-R8).
func TestFecha_Inicio(t *testing.T) {
	f := Fecha("2028-02-28").MasDias(1)
	if f != "2028-02-29" || f.Inicio().Format(time.RFC3339) != "2028-02-29T05:00:00Z" {
		t.Errorf("%s %s", f, f.Inicio())
	}
	if FechaLima(f.Inicio()) != f || FechaLima(f.Inicio().Add(-time.Nanosecond)) != "2028-02-28" {
		t.Error("Inicio y FechaLima no concuerdan")
	}
}

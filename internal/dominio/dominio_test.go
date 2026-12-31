package dominio

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func dec(t *testing.T, s string) Decimal {
	t.Helper()
	d, err := ParseDecimal(s)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return d
}

func opc(t *testing.T, s string) *Decimal {
	t.Helper()
	if s == "" {
		return nil
	}
	d := dec(t, s)
	return &d
}

func TestDecimal(t *testing.T) {
	for in, out := range map[string]string{
		"0": "0", "10": "10", "0.5": "0.5", "1.500000": "1.5", "0.000001": "0.000001", "999999999999.999999": "999999999999.999999",
	} {
		if got := dec(t, in).String(); got != out {
			t.Errorf("%s → %s, se esperaba %s", in, got, out)
		}
	}
	if s := (-dec(t, "0.5")).String(); s != "-0.5" {
		t.Errorf("negativo: %s", s)
	}
	for _, in := range []string{"", "-1", "+1", "01", "1.", ".5", "1.0000001", "1e3", "NaN", "1000000000000", " 1"} {
		if _, err := ParseDecimal(in); !errors.Is(err, ErrDecimal) {
			t.Errorf("%q debe rechazarse, fue %v", in, err)
		}
	}
	if _, err := MaxDecimal.Mas(1); !errors.Is(err, ErrRango) {
		t.Errorf("suma fuera de rango: %v", err)
	}
}

// Conversión a unidad base: cantidad × factor, HALF_UP a 6 decimales.
func TestConversionABase(t *testing.T) {
	for _, c := range []struct{ cantidad, factor, base string }{
		{"2", "12", "24"},
		{"0.5", "12", "6"},
		{"1.5", "0.333333", "0.5"},      // 0.4999995 → sube
		{"0.000001", "0.499999", "0"},   // se rechaza en el caso de uso
		{"0.000001", "0.5", "0.000001"}, // justo la mitad → sube
		{"3", "0.1", "0.3"},             // con double daría 0.30000000000000004
		{"999999999999.999999", "1", "999999999999.999999"},
	} {
		got, err := dec(t, c.cantidad).Por(dec(t, c.factor))
		if err != nil || got != dec(t, c.base) {
			t.Errorf("%s × %s = %s (%v), se esperaba %s", c.cantidad, c.factor, got, err, c.base)
		}
	}
	if _, err := MaxDecimal.Por(dec(t, "2")); !errors.Is(err, ErrRango) {
		t.Errorf("fuera de rango: %v", err)
	}
	if got, err := dec(t, "10").Entre(dec(t, "3")); err != nil || got != dec(t, "3.333333") {
		t.Errorf("10 / 3 = %s, %v", got, err)
	}
	if _, err := dec(t, "1").Entre(0); !errors.Is(err, ErrRango) {
		t.Errorf("división entre 0: %v", err)
	}
}

func TestCostoPromedio(t *testing.T) {
	for _, c := range []struct{ nombre, fisico, promedio, cantidad, costo, want string }{
		{"ponderado", "10", "3", "30", "5", "4.5"},
		{"redondeo HALF_UP", "1", "1", "2", "2", "1.666667"},
		{"sin físico manda el nuevo", "0", "9", "5", "2", "2"},
		{"primer ingreso", "0", "", "5", "2", "2"},
		{"promedio desconocido con stock", "8", "", "2", "7", "7"},
		{"sin costo conserva el promedio", "10", "3", "5", "", "3"},
		{"sin nada", "0", "", "5", "", ""},
		{"ingreso gratis", "10", "3", "10", "0", "1.5"},
		{"extremos sin desborde", "499999999999", "999999999999.999999", "499999999999", "999999999999.999999", "999999999999.999999"},
	} {
		t.Run(c.nombre, func(t *testing.T) {
			got, err := CostoPromedio(dec(t, c.fisico), opc(t, c.promedio), dec(t, c.cantidad), opc(t, c.costo))
			if err != nil {
				t.Fatal(err)
			}
			if want := opc(t, c.want); (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("promedio %v, se esperaba %v", got, want)
			}
		})
	}
}

func TestCostoPromedioSin(t *testing.T) {
	for _, c := range []struct{ nombre, fisico, promedio, cantidad, costo, want string }{
		{"deshace el ponderado", "40", "4.5", "30", "5", "3"},
		{"sin stock lo conserva", "30", "5", "30", "4", "5"},
		{"valor negativo lo conserva", "10", "15", "9", "20", "15"},
		{"lo que queda no vale nada", "20", "5", "10", "10", "0"},
		{"ingreso gratis", "20", "1.5", "10", "0", "3"},
		{"redondeo HALF_UP", "4", "1", "1", "2", "0.666667"},
		{"ingreso sin costo", "10", "3", "5", "", "3"},
		{"sin promedio", "10", "", "5", "2", ""},
		{"fuera de rango lo conserva", "2", "999999999999", "1.999999", "0", "999999999999"},
	} {
		t.Run(c.nombre, func(t *testing.T) {
			got := CostoPromedioSin(dec(t, c.fisico), opc(t, c.promedio), dec(t, c.cantidad), opc(t, c.costo))
			if want := opc(t, c.want); (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("promedio %v, se esperaba %v", got, want)
			}
		})
	}
}

func TestFecha(t *testing.T) {
	for _, s := range []string{"", "2026-02-30", "2026-1-1", "30/12/2026", "0000-01-01", "2026-12-30T00:00:00Z"} {
		if _, err := ParseFecha(s); err == nil {
			t.Errorf("%q debe rechazarse", s)
		}
	}
	// 04:59 UTC todavía es el día anterior en Lima (INV-R8).
	for in, want := range map[string]Fecha{"2026-12-31T04:59:59Z": "2026-12-30", "2026-12-31T05:00:00Z": "2026-12-31"} {
		ts, _ := time.Parse(time.RFC3339, in)
		if got := FechaLima(ts); got != want {
			t.Errorf("%s → %s, se esperaba %s", in, got, want)
		}
	}
}

func TestEstadoYCruceDelMinimo(t *testing.T) {
	ex := func(fisico, reservado, minimo string) Existencia {
		return Existencia{Fisico: dec(t, fisico), Reservado: dec(t, reservado), Minimo: opc(t, minimo)}
	}
	for _, c := range []struct {
		e    Existencia
		want EstadoStock
	}{
		{ex("0", "0", ""), StockAgotado}, {ex("5", "5", "1"), StockAgotado}, {ex("1", "0", ""), StockOK},
		{ex("5", "0", "5"), StockBajo}, {ex("8", "3", "5"), StockBajo}, {ex("6", "0", "5"), StockOK}, {ex("1", "0", "0"), StockOK},
	} {
		if got := c.e.Estado(); got != c.want {
			t.Errorf("%+v: %s, se esperaba %s", c.e, got, c.want)
		}
	}
	for _, c := range []struct {
		antes, despues Existencia
		want           bool
	}{
		{ex("10", "0", "5"), ex("5", "0", "5"), true},
		{ex("10", "0", "5"), ex("0", "0", "5"), true}, // directo a AGOTADO (R601)
		{ex("5", "0", "5"), ex("4", "0", "5"), false}, // ya estaba BAJO
		{ex("4", "0", "5"), ex("0", "0", "5"), false},
		{ex("0", "0", "5"), ex("3", "0", "5"), false}, // sube
		{ex("10", "0", ""), ex("0", "0", ""), false},  // sin mínimo
	} {
		if got := CruzoMinimo(c.antes, c.despues); got != c.want {
			t.Errorf("%s → %s: %v", c.antes.Fisico, c.despues.Fisico, got)
		}
	}
}

func lote(t *testing.T, codigo string, orden int, vence, fisico, reservado string) *Lote {
	l := &Lote{ID: uuid.NewSHA1(uuid.Nil, []byte(codigo)), Codigo: codigo, Orden: orden, Activo: true, Fisico: dec(t, fisico), Reservado: dec(t, reservado)}
	if vence != "" {
		l.FechaVencimiento = new(Fecha(vence))
	}
	return l
}

// R275: orden manual, luego FEFO, sin vencidos ni inactivos.
func TestRepartir(t *testing.T) {
	inactivo := lote(t, "INA", 0, "", "50", "0")
	inactivo.Activo = false
	lotes := []*Lote{
		lote(t, "SINV", 1, "", "4", "0"), lote(t, "TARDE", 1, "2027-06-01", "3", "0"), lote(t, "PRONTO", 1, "2027-01-15", "5", "2"),
		lote(t, "VENCIDO", 0, "2026-12-29", "9", "0"), lote(t, "PRIMERO", 0, "2028-01-01", "2", "0"),
		lote(t, "RESERVADO", 0, "", "6", "6"), lote(t, "HOY", 2, "2026-12-30", "1", "0"), inactivo,
	}
	for _, c := range []struct{ cantidad, partes, falta string }{
		{"1", "PRIMERO:1", "0"},
		{"6", "PRIMERO:2 PRONTO:3 TARDE:1", "0"},
		{"13", "PRIMERO:2 PRONTO:3 TARDE:3 SINV:4 HOY:1", "0"},
		{"15", "PRIMERO:2 PRONTO:3 TARDE:3 SINV:4 HOY:1", "2"},
	} {
		partes, falta := Repartir(lotes, dec(t, c.cantidad), "2026-12-30")
		var s []string
		for _, p := range partes {
			s = append(s, fmt.Sprintf("%s:%s", p.Lote.Codigo, p.Cantidad))
		}
		if got := strings.Join(s, " "); got != c.partes || falta != dec(t, c.falta) {
			t.Errorf("%s: %s falta %s; se esperaba %s falta %s", c.cantidad, got, falta, c.partes, c.falta)
		}
	}
}

func TestValidarMotivo(t *testing.T) {
	largo := strings.Repeat("ñ", 301)
	for _, c := range []struct {
		tipo   TipoDocumento
		codigo string
		texto  *string
		campos string // campos con error
	}{
		{Retiro, "MERMA", nil, ""}, {Retiro, "VENCIMIENTO", nil, ""}, {Retiro, "CONTEO", nil, "motivoCodigo"},
		{IngresoLibre, "DEVOLUCION", new(" "), ""}, {IngresoLibre, "MERMA", nil, "motivoCodigo"}, {IngresoLibre, "", nil, "motivoCodigo"},
		{Ajuste, "CONTEO", nil, ""}, {Ajuste, "OTRO", new("se cayó"), ""}, {Ajuste, "OTRO", nil, "motivo"}, {Ajuste, "OTRO", new("  "), "motivo"},
		{Retiro, "MERMA", &largo, "motivo"}, {Retiro, "MERMA", new("a\x00b"), "motivo"}, {Retiro, "MERMA", new("a\nb"), ""},
	} {
		errs := Errores{}
		ValidarMotivo(errs, c.tipo, c.codigo, c.texto)
		var ks []string
		for k := range errs {
			ks = append(ks, k)
		}
		if got := strings.Join(ks, ","); got != c.campos {
			t.Errorf("%s %s: errores %q, se esperaba %q", c.tipo, c.codigo, got, c.campos)
		}
	}
}

func TestLote_ValidarYModificar(t *testing.T) {
	errs := Errores{}
	cod, v := ValidarLote(errs, "", DatosLote{Codigo: " L-1 ", FechaVencimiento: new("2027-01-01")})
	if len(errs) != 0 || cod != "L-1" || v == nil || *v != "2027-01-01" {
		t.Fatalf("%q %v %v", cod, v, errs)
	}
	ValidarLote(errs, "p.", DatosLote{Codigo: " ", FechaVencimiento: new("2027-13-01")})
	if len(errs["p.codigo"]) != 1 || len(errs["p.fechaVencimiento"]) != 1 {
		t.Fatalf("%v", errs)
	}
	l := Lote{Codigo: "L-1", FechaVencimiento: v, Version: 3}
	if n, cambio := l.Modificar("L-1", new(*v)); cambio || n.Version != 3 {
		t.Errorf("sin cambios: %+v", n)
	}
	if n, cambio := l.Modificar("L-1", nil); !cambio || n.Version != 4 || n.FechaVencimiento != nil {
		t.Errorf("quitar vencimiento: %+v", n)
	}
}

func TestOrigenParcial(t *testing.T) {
	o := Origen{Cantidad: dec(t, "2"), Factor: dec(t, "12")}
	if p, err := o.Parcial(dec(t, "18")); err != nil || p.Cantidad != dec(t, "1.5") || p.Factor != o.Factor {
		t.Errorf("%+v %v", p, err)
	}
	if p, err := (Origen{Factor: dec(t, "1000000000")}).Parcial(1); err != nil || p.Cantidad != 1 {
		t.Errorf("nunca 0: %+v %v", p, err)
	}
}

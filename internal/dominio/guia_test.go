package dominio

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestValidarTraslado(t *testing.T) {
	privado := func() DatosTraslado {
		return DatosTraslado{
			FechaInicio: "2026-12-31", Modalidad: ModalidadPrivada, Vehiculo: &Vehiculo{Placa: "ABC123"}, PesoBrutoTotal: "10", UnidadPeso: "KGM",
			Conductor: &Conductor{TipoDocumento: "1", NumeroDocumento: "12345678", Nombres: "A", Apellidos: "B", Licencia: "Q12345678"},
		}
	}
	for nombre, c := range map[string]struct {
		cambiar func(*DatosTraslado)
		campos  string
	}{
		"privado": {func(*DatosTraslado) {}, ""},
		"público": {func(d *DatosTraslado) {
			d.Modalidad, d.Vehiculo, d.Conductor, d.Transportista = ModalidadPublica, nil, nil, &Transportista{RUC: "20100047218", RazonSocial: "T"}
		}, ""},
		"vacío":                {func(d *DatosTraslado) { *d = DatosTraslado{} }, "fechaInicio,modalidad,pesoBrutoTotal,unidadPeso"},
		"privado sin vehículo": {func(d *DatosTraslado) { d.Vehiculo, d.Conductor = nil, nil }, "conductor,vehiculo"},
		"público sin empresa":  {func(d *DatosTraslado) { d.Modalidad = ModalidadPublica }, "transportista"},
		"RUC con otro dígito":  {func(d *DatosTraslado) { d.Transportista = &Transportista{RUC: "20100047219", RazonSocial: " "} }, "transportista.razonSocial,transportista.ruc"},
		"placa con guion":      {func(d *DatosTraslado) { d.Vehiculo.Placa = "ABC-123" }, "vehiculo.placa"},
		"conductor vacío":      {func(d *DatosTraslado) { d.Conductor = &Conductor{} }, "conductor.apellidos,conductor.licencia,conductor.nombres,conductor.tipoDocumento"},
		"DNI corto":            {func(d *DatosTraslado) { d.Conductor.NumeroDocumento = "123" }, "conductor.numeroDocumento"},
		"pasaporte":            {func(d *DatosTraslado) { d.Conductor.TipoDocumento, d.Conductor.NumeroDocumento = "7", "ab 123" }, ""},
		"licencia larga":       {func(d *DatosTraslado) { d.Conductor.Licencia = strings.Repeat("9", 21) }, "conductor.licencia"},
		"peso 0":               {func(d *DatosTraslado) { d.PesoBrutoTotal = "0.0" }, "pesoBrutoTotal"},
		"unidad de peso":       {func(d *DatosTraslado) { d.UnidadPeso = "NIU" }, "unidadPeso"},
		"fecha":                {func(d *DatosTraslado) { d.FechaInicio = "2026-02-30" }, "fechaInicio"},
	} {
		d := privado()
		c.cambiar(&d)
		errs := Errores{}
		ValidarTraslado(errs, "", d)
		if got := strings.Join(slices.Sorted(maps.Keys(errs)), ","); got != c.campos {
			t.Errorf("%s: errores en %q, se esperaban en %q", nombre, got, c.campos)
		}
	}
	d := privado()
	d.Conductor.Nombres, d.Conductor.TipoDocumento, d.Conductor.NumeroDocumento, d.PesoBrutoTotal = " Ana ", "7", "ab 123", "10.50"
	if l := ValidarTraslado(Errores{}, "", d); l.Conductor.Nombres != "Ana" || l.Conductor.NumeroDocumento != "AB123" || l.PesoBrutoTotal != "10.5" || d.Conductor.Nombres != " Ana " {
		t.Errorf("sin limpiar, o cambió el original: %+v %+v", l, l.Conductor)
	}
}

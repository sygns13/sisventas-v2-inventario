package dominio

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/peru"
)

// EstadoGuia de remisión de una transferencia (H-INV-06).
type EstadoGuia string

// Estados de la guía.
const (
	GuiaPendiente EstadoGuia = "PENDIENTE" // sin respuesta de SUNAT
	GuiaAceptada  EstadoGuia = "ACEPTADA"
	GuiaRechazada EstadoGuia = "RECHAZADA" // se puede corregir y reenviar
)

// estadosGuia: los de Facturación (11) y cómo se ven aquí.
var estadosGuia = map[string]EstadoGuia{
	"FIRMADO": GuiaPendiente, "ENVIADO": GuiaPendiente, "ACEPTADO": GuiaAceptada, "OBSERVADO": GuiaAceptada, "RECHAZADO": GuiaRechazada,
}

// EstadoDeGuia traduce el estado que publica Facturación.
func EstadoDeGuia(facturacion string) (EstadoGuia, bool) {
	e, ok := estadosGuia[facturacion]
	return e, ok
}

// Guia de remisión de una transferencia. La numera y emite Facturación: hasta
// entonces, sin ID, serie ni número.
type Guia struct {
	ID       *uuid.UUID
	Estado   EstadoGuia
	Serie    string
	Numero   int
	Version  int64 // la de la guía en Facturación; 0 = aún no se emite
	Traslado DatosTraslado
}

// Modalidades de traslado (catálogo SUNAT 18).
const (
	ModalidadPublica = "01"
	ModalidadPrivada = "02"
)

// MotivoTraslado: catálogo SUNAT 20, entre establecimientos de la misma empresa.
const MotivoTraslado = "04"

const (
	maxNombre   = 250
	maxLicencia = 20
)

// DatosTraslado que pide la guía, con la forma común de los contratos
// (_tipos/traslado: también es el de Ventas).
type DatosTraslado struct {
	FechaInicio    string         `json:"fechaInicio"`
	Modalidad      string         `json:"modalidad"`
	Transportista  *Transportista `json:"transportista,omitempty"`
	Vehiculo       *Vehiculo      `json:"vehiculo,omitempty"`
	Conductor      *Conductor     `json:"conductor,omitempty"`
	PesoBrutoTotal string         `json:"pesoBrutoTotal"`
	UnidadPeso     string         `json:"unidadPeso"`
}

// Transportista del transporte público.
type Transportista struct {
	RUC         string `json:"ruc"`
	RazonSocial string `json:"razonSocial"`
}

// Vehiculo del transporte privado.
type Vehiculo struct {
	Placa string `json:"placa"`
}

// Conductor del transporte privado. TipoDocumento: catálogo SUNAT 06.
type Conductor struct {
	TipoDocumento   string `json:"tipoDocumento"`
	NumeroDocumento string `json:"numeroDocumento"`
	Nombres         string `json:"nombres"`
	Apellidos       string `json:"apellidos"`
	Licencia        string `json:"licencia"`
}

var (
	rePlaca         = regexp.MustCompile(`^[0-9A-Z]{6,8}$`)
	reTipoDocumento = regexp.MustCompile(`^[0-9A-Z]$`)
)

// ValidarTraslado comprueba los datos y los devuelve recortados; prefijo es la
// ruta del campo ("guia.datosTraslado."). Que la fecha no haya pasado lo
// comprueba el caso de uso, con la hora de la BD.
func ValidarTraslado(errs Errores, prefijo string, d DatosTraslado) DatosTraslado {
	texto := func(campo string, v *string, largo int) {
		if *v = strings.TrimSpace(*v); *v == "" {
			errs.Agregar(prefijo+campo, "Es obligatorio.")
			return
		}
		validarTexto(errs, prefijo+campo, *v, largo, unicode.IsControl)
	}
	if _, err := ParseFecha(d.FechaInicio); err != nil {
		errs.Agregar(prefijo+"fechaInicio", "No es una fecha válida (AAAA-MM-DD).")
	}
	switch d.Modalidad {
	case ModalidadPublica:
		if d.Transportista == nil {
			errs.Agregar(prefijo+"transportista", "Es obligatorio en el transporte público.")
		}
	case ModalidadPrivada:
		if d.Vehiculo == nil {
			errs.Agregar(prefijo+"vehiculo", "Es obligatorio en el transporte privado.")
		}
		if d.Conductor == nil {
			errs.Agregar(prefijo+"conductor", "Es obligatorio en el transporte privado.")
		}
	default:
		errs.Agregar(prefijo+"modalidad", "Debe ser 01 (transporte público) o 02 (privado).")
	}
	if d.Transportista != nil {
		t := *d.Transportista
		if t.RUC = strings.TrimSpace(t.RUC); peru.ValidarRUC(t.RUC) != nil {
			errs.Agregar(prefijo+"transportista.ruc", "No es un RUC válido.")
		}
		texto("transportista.razonSocial", &t.RazonSocial, maxNombre)
		d.Transportista = &t
	}
	if d.Vehiculo != nil {
		v := *d.Vehiculo
		if v.Placa = strings.TrimSpace(v.Placa); !rePlaca.MatchString(v.Placa) {
			errs.Agregar(prefijo+"vehiculo.placa", "Debe tener de 6 a 8 letras mayúsculas o números, sin guion.")
		}
		d.Vehiculo = &v
	}
	if d.Conductor != nil {
		c := *d.Conductor
		c.NumeroDocumento = peru.Normalizar(c.NumeroDocumento)
		switch {
		case !reTipoDocumento.MatchString(c.TipoDocumento):
			errs.Agregar(prefijo+"conductor.tipoDocumento", "Debe ser un código del catálogo SUNAT 06.")
		case peru.ValidarDocumento(peru.Tipo{Codigo: c.TipoDocumento}, c.NumeroDocumento) != nil:
			errs.Agregar(prefijo+"conductor.numeroDocumento", "No es válido para ese tipo de documento.")
		}
		texto("conductor.nombres", &c.Nombres, maxNombre)
		texto("conductor.apellidos", &c.Apellidos, maxNombre)
		texto("conductor.licencia", &c.Licencia, maxLicencia)
		d.Conductor = &c
	}
	if p, err := ParseDecimal(d.PesoBrutoTotal); err != nil || p == 0 {
		errs.Agregar(prefijo+"pesoBrutoTotal", "Debe ser un número mayor que 0, con hasta 12 enteros y 6 decimales.")
	} else {
		d.PesoBrutoTotal = p.String()
	}
	if d.UnidadPeso != "KGM" && d.UnidadPeso != "TNE" {
		errs.Agregar(prefijo+"unidadPeso", "Debe ser KGM (kilogramos) o TNE (toneladas).")
	}
	return d
}

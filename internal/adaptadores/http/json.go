package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/problem"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// maxCuerpo: 500 líneas con lote nuevo caben de sobra.
const maxCuerpo = 512 << 10

const msgObligatorio = "Es obligatorio."

var reIfMatch = regexp.MustCompile(`^"([1-9][0-9]{0,8})"$`)

// errPeticion: petición mal formada (400): JSON roto, sin If-Match…
type errPeticion string

func (e errPeticion) Error() string { return string(e) }

// leerJSON decodifica el cuerpo en v sin admitir campos desconocidos
// (additionalProperties: false del contrato): tenantId… → 422.
func leerJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCuerpo))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return errPeticion("El cuerpo debe tener un solo objeto JSON.")
		}
		return nil
	}
	var tipo *json.UnmarshalTypeError
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &tipo) && tipo.Field != "":
		return dominio.Validacion(tipo.Field, "Tipo de dato inválido.")
	case errors.As(err, &mbe):
		return &problem.Problem{Status: http.StatusRequestEntityTooLarge, Detail: "El cuerpo de la petición es demasiado grande."}
	}
	if campo, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		campo, _ = strconv.Unquote(campo)
		return dominio.Validacion(campo, "Campo no permitido.")
	}
	return errPeticion("El cuerpo no es un JSON válido.")
}

// obligatorio devuelve *v; si falta, agrega el error del campo.
func obligatorio[T any](errs dominio.Errores, campo string, v *T) (cero T) {
	if v == nil {
		errs.Agregar(campo, msgObligatorio)
		return cero
	}
	return *v
}

// leerUUID interpreta un id del cuerpo; mal formado → error del campo.
func leerUUID(errs dominio.Errores, campo string, v *string) *uuid.UUID {
	if v == nil {
		return nil
	}
	id, err := uuid.Parse(*v)
	if err != nil {
		errs.Agregar(campo, "No es un identificador válido.")
		return nil
	}
	return &id
}

func uuidObligatorio(errs dominio.Errores, campo string, v *string) uuid.UUID {
	if v == nil {
		errs.Agregar(campo, msgObligatorio)
	}
	if id := leerUUID(errs, campo, v); id != nil {
		return *id
	}
	return uuid.Nil
}

// leerIfMatch lee la versión de If-Match: "<version>".
func leerIfMatch(r *http.Request) (int, error) {
	v := r.Header.Get("If-Match")
	if v == "" {
		return 0, errPeticion(`Falta la cabecera If-Match con la versión del recurso (p. ej. "3").`)
	}
	m := reIfMatch.FindStringSubmatch(v)
	if m == nil {
		return 0, errPeticion(`If-Match debe ser la versión entre comillas (p. ej. "3").`)
	}
	n, _ := strconv.Atoi(m[1])
	return n, nil
}

// idRecurso lee {id}; un id que no es UUID no existe (404).
func idRecurso(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return uuid.Nil, dominio.ErrNoEncontrado
	}
	return id, nil
}

func escribirJSON(w http.ResponseWriter, r *http.Request, estado int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		escribirError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(estado)
	if _, err := w.Write(b); err != nil {
		slog.DebugContext(r.Context(), "escribir respuesta", slog.Any("error", err))
	}
}

func ponerETag(w http.ResponseWriter, version int) {
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.Itoa(version)))
}

// escribirError traduce los errores de dominio a RFC 9457.
func escribirError(w http.ResponseWriter, r *http.Request, err error) {
	var val *dominio.ErrValidacion
	var pet errPeticion
	var prob *problem.Problem
	var avisos *aplicacion.ErrAvisos
	switch {
	case errors.As(err, &val):
		p := problem.New(http.StatusUnprocessableEntity, "Revise los campos marcados.").With("errors", val.Campos)
		p.Title = "Datos inválidos"
		problem.Write(w, r, p)
	case errors.As(err, &pet):
		problem.Write(w, r, problem.BadRequest(string(pet)))
	case errors.Is(err, dominio.ErrNoEncontrado):
		problem.Write(w, r, problem.NotFound("Recurso no encontrado."))
	case errors.Is(err, dominio.ErrNoAsignado):
		problem.Write(w, r, problem.Forbidden(aplicacion.MsgNoAsignado))
	case errors.Is(err, dominio.ErrSinPerfil):
		problem.Write(w, r, problem.Forbidden(aplicacion.MsgSinPerfil))
	case errors.Is(err, dominio.ErrModuloApagado):
		problem.Write(w, r, problem.Conflict("El módulo Inventario está desactivado en esta empresa."))
	case errors.Is(err, dominio.ErrSinConteoInicial):
		problem.Write(w, r, problem.Conflict("El inventario no está en conteo inicial."))
	case errors.As(err, &avisos):
		problem.Write(w, r, problemaAvisos(avisos))
	case errors.Is(err, dominio.ErrVersion):
		problem.Write(w, r, problem.New(http.StatusPreconditionFailed,
			"El recurso cambió desde que lo leyó (If-Match): vuelva a cargarlo."))
	case errors.As(err, &prob):
		problem.Write(w, r, prob)
	default:
		problem.Write(w, r, problem.Internal(err))
	}
}

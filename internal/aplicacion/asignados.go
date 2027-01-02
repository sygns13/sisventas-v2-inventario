package aplicacion

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Establecimientos asignados al usuario (H-INV-11, INV-R9): los comandos y las
// consultas solo llegan a los suyos. Salen de la réplica de Organización, no del
// token: un cambio rige sin volver a iniciar sesión. No se aplica al gRPC ni a
// los consumidores de eventos: Ventas y Compras validan a su usuario.

// Mensajes del 403.
const (
	// MsgNoAsignado no dice si el establecimiento existe.
	MsgNoAsignado = "No tiene asignado ese establecimiento."
	MsgSinPerfil  = "Su usuario no está habilitado en Inventario. Avise al administrador de su empresa."
)

// Usuario que hace una consulta.
type Usuario struct {
	ID string // sub del token
	// LeeTodos: sin ningún establecimiento asignado, lee todos (R684).
	LeeTodos bool
}

// Asignacion de un usuario. El valor cero no deja pasar nada.
type Asignacion struct {
	Todos            bool
	Establecimientos []uuid.UUID
}

// Asignaciones: la réplica de los usuarios.
type Asignaciones interface {
	// AsignacionDe devuelve dominio.ErrSinPerfil si el usuario no está en la
	// réplica o está inactivo.
	AsignacionDe(ctx context.Context, usuario string) (Asignacion, error)
}

// Permite informa si el establecimiento es del usuario.
func (a Asignacion) Permite(establecimiento uuid.UUID) bool {
	return a.Todos || slices.Contains(a.Establecimientos, establecimiento)
}

// Exigir devuelve dominio.ErrNoAsignado si alguno no es del usuario.
func (a Asignacion) Exigir(establecimientos ...uuid.UUID) error {
	for _, e := range establecimientos {
		if !a.Permite(e) {
			return dominio.ErrNoAsignado
		}
	}
	return nil
}

// exigirPedido: el establecimiento de un filtro opcional. Sin él no hay nada
// que exigir: la consulta devuelve solo los suyos.
func (a Asignacion) exigirPedido(establecimiento *uuid.UUID) error {
	if establecimiento == nil {
		return nil
	}
	return a.Exigir(*establecimiento)
}

// asignacionDe lee la del usuario. Sin perfil lo deja en el log: no es un
// rechazo normal, le falta la réplica (R685).
func asignacionDe(ctx context.Context, r Asignaciones, usuario string) (Asignacion, error) {
	a, err := r.AsignacionDe(ctx, usuario)
	if errors.Is(err, dominio.ErrSinPerfil) {
		slog.WarnContext(ctx, "usuario sin perfil activo en la réplica de Organización", slog.String("usuario_id", usuario))
	}
	return a, err
}

// exigirAsignados, en la transacción de un comando: rige para todos los roles.
func exigirAsignados(ctx context.Context, tx Tx, actor string, establecimientos ...uuid.UUID) error {
	a, err := asignacionDe(ctx, tx, actor)
	if err != nil {
		return err
	}
	return a.Exigir(establecimientos...)
}

// Asignacion con la que consulta el usuario. El adaptador la lee una vez por
// petición.
func (c *Consultas) Asignacion(ctx context.Context, u Usuario) (Asignacion, error) {
	a, err := asignacionDe(ctx, c.l, u.ID)
	if err == nil && u.LeeTodos && len(a.Establecimientos) == 0 {
		a.Todos = true
	}
	return a, err
}

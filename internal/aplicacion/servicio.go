package aplicacion

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Servicio implementa los casos de uso de Inventario. El tenant sale siempre
// del contexto (token): lo aplica Repositorio.EnTx. actor es el sub del token.
type Servicio struct {
	repo       Repositorio
	reservaTTL time.Duration
	nuevoID    func() (uuid.UUID, error)
}

// NuevoServicio crea el servicio. reservaTTL: cuánto espera una reserva la
// confirmación de su venta (INV-R5).
func NuevoServicio(repo Repositorio, reservaTTL time.Duration) *Servicio {
	return &Servicio{repo: repo, reservaTTL: reservaTTL, nuevoID: uuid.NewV7}
}

func (s *Servicio) id() (uuid.UUID, error) {
	id, err := s.nuevoID()
	if err != nil {
		return uuid.Nil, fmt.Errorf("aplicacion: generar id: %w", err)
	}
	return id, nil
}

// enTx abre la transacción de un comando: con el módulo apagado lo rechaza
// (H-INV-09); INICIALIZANDO los admite (R602).
func (s *Servicio) enTx(ctx context.Context, fn func(tx Tx, estado EstadoInventario) error) error {
	return s.repo.EnTx(ctx, func(tx Tx) error {
		estado, err := tx.EstadoInventario(ctx)
		if err != nil {
			return err
		}
		if estado == Apagado {
			return dominio.ErrModuloApagado
		}
		return fn(tx, estado)
	})
}

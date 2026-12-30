package aplicacion

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Servicio implementa los casos de uso de Inventario. El tenant sale siempre
// del contexto (token): lo aplica Repositorio.EnTx. actor es el sub del token.
type Servicio struct {
	repo    Repositorio
	nuevoID func() (uuid.UUID, error)
}

// NuevoServicio crea el servicio.
func NuevoServicio(repo Repositorio) *Servicio {
	return &Servicio{repo: repo, nuevoID: uuid.NewV7}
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

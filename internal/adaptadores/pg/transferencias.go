package pg

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// filaGuia: documentos_movimiento.guia.
type filaGuia struct {
	Estado        string                `json:"estado"`
	Serie         string                `json:"serie,omitempty"`
	Numero        int                   `json:"numero,omitempty"`
	GuiaID        *uuid.UUID            `json:"guiaId,omitempty"`
	Version       int64                 `json:"version"`
	DatosTraslado dominio.DatosTraslado `json:"datosTraslado"`
}

// aGuia: NULL si no lleva.
func aGuia(g *dominio.Guia) ([]byte, error) {
	if g == nil {
		return nil, nil
	}
	return json.Marshal(filaGuia{Estado: string(g.Estado), Serie: g.Serie, Numero: g.Numero, GuiaID: g.ID, Version: g.Version, DatosTraslado: g.Traslado})
}

func (t *txPG) Establecimientos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]aplicacion.Establecimiento, error) {
	fs, err := t.q.Establecimientos(ctx, ids)
	out := make(map[uuid.UUID]aplicacion.Establecimiento, len(fs))
	for _, f := range fs {
		out[f.ID] = aplicacion.Establecimiento{ID: f.ID, CodigoSunat: f.CodigoSunat, Nombre: f.Nombre, Direccion: f.Direccion, Ubigeo: f.Ubigeo}
	}
	return out, err
}

func (t *txPG) FacturacionActiva(ctx context.Context) (bool, error) {
	on, err := t.q.FacturacionActiva(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return on.Bool || !on.Valid, err
}

func (t *txPG) GuiaParaActualizar(ctx context.Context, transferencia uuid.UUID) (dominio.Guia, error) {
	b, err := t.q.GuiaParaActualizar(ctx, transferencia)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && b == nil) {
		return dominio.Guia{}, dominio.ErrNoEncontrado
	}
	if err != nil {
		return dominio.Guia{}, err
	}
	return deGuia(b)
}

func deGuia(b []byte) (dominio.Guia, error) {
	var f filaGuia
	err := json.Unmarshal(b, &f)
	return dominio.Guia{
		ID: f.GuiaID, Estado: dominio.EstadoGuia(f.Estado), Serie: f.Serie, Numero: f.Numero, Version: f.Version, Traslado: f.DatosTraslado,
	}, err
}

func (t *txPG) GuardarGuia(ctx context.Context, transferencia uuid.UUID, g dominio.Guia) error {
	b, err := aGuia(&g)
	if err != nil {
		return err
	}
	return filas(1, "documentos_movimiento")(t.q.GuardarGuia(ctx, sqlc.GuardarGuiaParams{ID: transferencia, Guia: b}))
}

package pg

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

func (t *txPG) DocumentosDeRecepcion(ctx context.Context, compra, recepcion uuid.UUID) (map[dominio.TipoDocumento]dominio.Documento, error) {
	if err := t.q.BloquearCompra(ctx, compra.String()); err != nil {
		return nil, err
	}
	fs, err := t.q.DocumentosDeRecepcion(ctx, recepcion)
	out := make(map[dominio.TipoDocumento]dominio.Documento, len(fs))
	for _, f := range fs {
		out[dominio.TipoDocumento(f.Tipo)] = dominio.Documento{
			ID: f.ID, Tipo: dominio.TipoDocumento(f.Tipo), EstablecimientoID: f.EstablecimientoID, CreadoEn: f.CreadoEn,
			Referencia: &dominio.Referencia{Tipo: dominio.ReferenciaCompra, ID: f.CompraID, RecepcionID: &recepcion},
		}
	}
	return out, err
}

func (t *txPG) LotesPorCodigo(ctx context.Context, establecimiento uuid.UUID, codigos []aplicacion.CodigoLote) (map[aplicacion.CodigoLote]uuid.UUID, error) {
	b, err := json.Marshal(codigos)
	if err != nil {
		return nil, err
	}
	fs, err := t.q.LotesPorCodigo(ctx, sqlc.LotesPorCodigoParams{Codigos: b, EstablecimientoID: establecimiento})
	out := make(map[aplicacion.CodigoLote]uuid.UUID, len(fs))
	for _, f := range fs {
		out[aplicacion.CodigoLote{ProductoID: f.ProductoID, Codigo: f.Codigo}] = f.ID
	}
	return out, err
}

func (t *txPG) GuardarCostosReposicion(ctx context.Context, cs []aplicacion.CostoReposicion, en time.Time) error {
	fs := make([]filaCosto, 0, len(cs))
	for _, c := range cs {
		fs = append(fs, filaCosto{ProductoID: c.ProductoID, ProductoUnidadID: c.UnidadID, Costo: c.Costo.String()})
	}
	b, err := json.Marshal(fs)
	if err != nil {
		return err
	}
	return t.q.GuardarCostosReposicion(ctx, sqlc.GuardarCostosReposicionParams{TenantID: t.tenant, Costos: b, ActualizadoEn: en})
}

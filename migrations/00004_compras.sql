-- Ingresos de compras y su reversión (07-inventario T5; H-INV-03).

-- +goose Up

-- Una compra se puede recibir, revertir y volver a recibir: cada recepción lleva su id y se ingresa y se revierte una
-- sola vez, pase lo que pase con los eventos.
ALTER TABLE documentos_movimiento
  ADD COLUMN recepcion_id uuid,
  ADD CONSTRAINT documentos_recepcion CHECK (recepcion_id IS NULL OR referencia_tipo IS NOT DISTINCT FROM 'COMPRA');
CREATE UNIQUE INDEX documentos_compra ON documentos_movimiento (tenant_id, recepcion_id, tipo) WHERE recepcion_id IS NOT NULL;

-- +goose Down
DROP INDEX documentos_compra;
ALTER TABLE documentos_movimiento DROP CONSTRAINT documentos_recepcion, DROP COLUMN recepcion_id;

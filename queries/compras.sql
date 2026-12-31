-- Ingresos de compras (07-inventario T5). Corren en la transacción de la inbox, con el tenant fijado.
-- Orden de los bloqueos: compra → existencias → lotes → costos de reposición.

-- Serializa los eventos de una misma compra.
-- name: BloquearCompra :exec
SELECT pg_advisory_xact_lock(hashtextextended(@compra_id::text, 0));

-- name: DocumentosDeRecepcion :many
SELECT id, tipo, establecimiento_id, referencia_id::text AS compra_id, creado_en FROM documentos_movimiento
 WHERE recepcion_id = @recepcion_id::uuid AND tipo IN ('COMPRA', 'REVERSION');

-- Con las existencias ya bloqueadas nadie crea otro lote de esos productos.
-- name: LotesPorCodigo :many
SELECT c.producto_id::uuid AS producto_id, c.codigo::text AS codigo, l.id
  FROM jsonb_to_recordset(@codigos::jsonb) AS c(producto_id uuid, codigo text)
  JOIN lotes l ON l.producto_id = c.producto_id AND l.establecimiento_id = @establecimiento_id AND lower(l.codigo) = lower(c.codigo);

-- En orden, para que dos compras de los mismos productos en establecimientos distintos no se crucen (INV-NF3).
-- name: GuardarCostosReposicion :exec
INSERT INTO costos_reposicion (tenant_id, producto_id, producto_unidad_id, costo, actualizado_en)
SELECT @tenant_id::uuid, c.producto_id, c.producto_unidad_id, c.costo, @actualizado_en::timestamptz
  FROM jsonb_to_recordset(@costos::jsonb) AS c(producto_id uuid, producto_unidad_id uuid, costo numeric)
 ORDER BY c.producto_unidad_id
ON CONFLICT (tenant_id, producto_unidad_id)
DO UPDATE SET producto_id = excluded.producto_id, costo = excluded.costo, actualizado_en = excluded.actualizado_en;

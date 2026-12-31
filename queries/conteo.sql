-- Módulo apagado y conteo inicial (07-inventario T7; H-INV-09). El candado es la fila de estado_tenant: quien cuenta u
-- omite un evento en INICIALIZANDO la toma compartida; quien cambia el estado, exclusiva. Va antes que cualquier otro.

-- Espera a un cambio de estado en curso y devuelve el que quedó.
-- name: EstadoInventarioCompartido :one
SELECT estado FROM estado_tenant FOR SHARE;

-- name: EstadoInventarioParaActualizar :one
SELECT estado, version FROM estado_tenant FOR UPDATE;

-- name: ActivarInventario :one
UPDATE estado_tenant SET estado = 'ACTIVO', version = version + 1 WHERE estado = 'INICIALIZANDO' RETURNING version;

-- name: BorrarConteoInicial :exec
WITH lineas AS (DELETE FROM conteo_inicial_lineas)
DELETE FROM conteo_inicial;

-- Contar otra vez actualiza la hora.
-- name: GuardarLineasConteo :exec
INSERT INTO conteo_inicial_lineas (tenant_id, establecimiento_id, producto_id, lote_id, contado_en)
SELECT @tenant_id::uuid, @establecimiento_id::uuid, l.producto_id, l.lote_id, @contado_en::timestamptz
  FROM jsonb_to_recordset(@lineas::jsonb) AS l(producto_id uuid, lote_id uuid)
 ORDER BY l.producto_id, l.lote_id
ON CONFLICT ON CONSTRAINT conteo_inicial_lineas_unica DO UPDATE SET contado_en = EXCLUDED.contado_en;

-- 0 filas: ya estaba cerrado.
-- name: CerrarConteoInicial :execrows
INSERT INTO conteo_inicial (tenant_id, establecimiento_id, cerrado_por) VALUES (@tenant_id, @establecimiento_id, @cerrado_por)
ON CONFLICT DO NOTHING;

-- name: EstablecimientosActivosConteo :many
SELECT e.id, (c.establecimiento_id IS NOT NULL)::boolean AS cerrado
  FROM r_establecimientos e
  LEFT JOIN conteo_inicial c ON c.tenant_id = e.tenant_id AND c.establecimiento_id = e.id
 WHERE e.activo ORDER BY e.codigo, e.id;

-- Lo que el usuario debe revisar antes de cerrar esos establecimientos: el stock que nadie contó (sin_contar) y lo
-- contado que se movió después, según los eventos omitidos. Un producto con varios lotes vale por el que se contó antes; en conteos, la
-- segunda parte son los que se contaron y quedaron en 0.
-- name: AvisosConteoInicial :many
WITH tenencias AS (
  SELECT e.establecimiento_id, e.producto_id, l.id AS lote_id
    FROM existencias e
    LEFT JOIN lotes l ON l.tenant_id = e.tenant_id AND l.producto_id = e.producto_id AND l.establecimiento_id = e.establecimiento_id AND l.fisico > 0
   WHERE e.fisico > 0 AND e.establecimiento_id = ANY(@establecimientos::uuid[])
), conteos AS (
  SELECT t.establecimiento_id, t.producto_id, bool_or(c.contado_en IS NULL) AS sin_contar, min(c.contado_en) AS desde
    FROM tenencias t
    LEFT JOIN conteo_inicial_lineas c ON c.establecimiento_id = t.establecimiento_id AND c.producto_id = t.producto_id
                                     AND c.lote_id IS NOT DISTINCT FROM t.lote_id
   GROUP BY t.establecimiento_id, t.producto_id
  UNION ALL
  SELECT c.establecimiento_id, c.producto_id, false, max(c.contado_en)
    FROM conteo_inicial_lineas c
   WHERE c.establecimiento_id = ANY(@establecimientos::uuid[])
     AND NOT EXISTS (SELECT 1 FROM tenencias t WHERE t.establecimiento_id = c.establecimiento_id AND t.producto_id = c.producto_id)
   GROUP BY c.establecimiento_id, c.producto_id
), omitidos AS (
  SELECT o.establecimiento_id, p.producto_id, max(o.recibido_en) AS ultimo
    FROM eventos_omitidos o
   CROSS JOIN LATERAL unnest(o.productos) AS p(producto_id)
   WHERE o.establecimiento_id = ANY(@establecimientos::uuid[]) AND o.productos IS NOT NULL
     AND o.recibido_en > (SELECT min(contado_en) FROM conteo_inicial_lineas)
   GROUP BY o.establecimiento_id, p.producto_id
)
SELECT c.establecimiento_id, c.producto_id, c.sin_contar::boolean AS sin_contar, count(*) OVER ()::bigint AS total
  FROM conteos c
  LEFT JOIN omitidos o ON o.establecimiento_id = c.establecimiento_id AND o.producto_id = c.producto_id
 WHERE c.sin_contar OR o.ultimo > c.desde
 ORDER BY c.establecimiento_id, c.producto_id
 LIMIT @maximo;

-- Lo que movió una venta: según el kardex si se descontó, o su confirmación omitida.
-- name: StockDeVenta :one
SELECT x.establecimiento_id::uuid AS establecimiento_id, x.productos::uuid[] AS productos FROM (
  SELECT d.establecimiento_id, array_agg(DISTINCT m.producto_id) AS productos
    FROM documentos_movimiento d
    JOIN movimientos m ON m.documento_id = d.id AND m.registrado_en = d.creado_en AND m.tipo = 'SALIDA_VENTA'
   WHERE d.referencia_tipo = 'VENTA' AND d.referencia_id = @referencia::text AND d.tipo = 'VENTA'
   GROUP BY d.establecimiento_id
  UNION ALL
  SELECT o.establecimiento_id, o.productos FROM eventos_omitidos o WHERE o.referencia_id = @venta_id::uuid AND o.productos IS NOT NULL
) x LIMIT 1;

-- Hora de la sentencia: se compara con la de los conteos, que se lee igual.
-- name: OmitirEvento :exec
INSERT INTO eventos_omitidos (event_id, tenant_id, tipo, recibido_en, referencia_id, establecimiento_id, productos)
VALUES (@event_id, @tenant_id, @tipo, clock_timestamp(), @referencia_id, @establecimiento_id, sqlc.narg(productos)::uuid[])
ON CONFLICT DO NOTHING;

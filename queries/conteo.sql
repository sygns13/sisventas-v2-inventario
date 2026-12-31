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
-- contado que se movió después (conteo_inicial_productos, 00007).
-- name: AvisosConteoInicial :many
SELECT establecimiento_id::uuid AS establecimiento_id, producto_id::uuid AS producto_id, sin_contar::boolean AS sin_contar, count(*) OVER ()::bigint AS total
  FROM conteo_inicial_productos(@establecimientos::uuid[]) WHERE sin_contar OR movido
 ORDER BY establecimiento_id, producto_id LIMIT @maximo;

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

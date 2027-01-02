-- Movimientos, ajustes y lotes (07-inventario T3). Corren en datos.InTenantTx: RLS filtra por tenant.
-- Orden de los bloqueos (INV-NF3): existencias por producto y, después, lotes por producto e id.

-- name: EstadoInventario :one
SELECT estado FROM estado_tenant;

-- name: EstablecimientoActivo :one
SELECT activo FROM r_establecimientos WHERE id = @id;

-- Sin filas: el usuario no está en la réplica o está inactivo. En una sola sentencia, para no mezclar el usuario con los
-- establecimientos de otra versión.
-- name: AsignacionDeUsuario :one
SELECT u.todos_establecimientos,
       ARRAY(SELECT e.establecimiento_id FROM r_usuario_establecimientos e
              WHERE e.tenant_id = u.tenant_id AND e.usuario_id = u.usuario_id)::uuid[] AS establecimientos
  FROM r_usuarios u WHERE u.usuario_id = @usuario_id AND u.activo;

-- name: Productos :many
SELECT id, codigo, nombre, controla_lotes, stock_minimo FROM r_productos WHERE id = ANY(@ids::uuid[]);

-- name: UnidadesDeProductos :many
SELECT id, producto_id, abreviatura, codigo_sunat, factor, es_base FROM r_producto_unidades WHERE producto_id = ANY(@productos::uuid[]) ORDER BY factor, id;

-- Hora de la sentencia, no la del inicio de la transacción (now()).
-- name: Ahora :one
SELECT clock_timestamp()::timestamptz AS ahora;

-- name: CrearExistencias :exec
INSERT INTO existencias (tenant_id, producto_id, establecimiento_id)
SELECT @tenant_id::uuid, p, @establecimiento_id::uuid FROM unnest(@productos::uuid[]) AS p ORDER BY p
ON CONFLICT DO NOTHING;

-- name: ExistenciasParaActualizar :many
SELECT producto_id, fisico, reservado, costo_promedio, version FROM existencias
 WHERE establecimiento_id = @establecimiento_id AND producto_id = ANY(@productos::uuid[])
 ORDER BY producto_id FOR UPDATE;

-- name: LotesParaActualizar :many
SELECT * FROM lotes
 WHERE id = ANY(@ids::uuid[])
    OR (establecimiento_id = @establecimiento_id AND producto_id = ANY(@elegir::uuid[]) AND activo AND fisico > reservado)
 ORDER BY producto_id, id FOR UPDATE;

-- name: MayorOrden :many
SELECT producto_id, max(orden)::integer AS orden FROM lotes
 WHERE establecimiento_id = @establecimiento_id AND producto_id = ANY(@productos::uuid[]) AND activo
 GROUP BY producto_id;

-- name: CodigosLoteEnUso :many
SELECT DISTINCT c.producto_id::uuid AS producto_id, c.codigo::text AS codigo
  FROM jsonb_to_recordset(@codigos::jsonb) AS c(producto_id uuid, codigo text)
  JOIN lotes l ON l.producto_id = c.producto_id AND l.establecimiento_id = @establecimiento_id
              AND lower(l.codigo) = lower(c.codigo) AND l.id <> @excluir;

-- name: LoteParaActualizar :one
SELECT * FROM lotes WHERE id = @id FOR UPDATE;

-- name: EstablecimientosDeLotes :many
SELECT DISTINCT establecimiento_id FROM lotes WHERE id = ANY(@ids::uuid[]);

-- name: LotesActivosParaActualizar :many
SELECT * FROM lotes WHERE establecimiento_id = @establecimiento_id AND producto_id = @producto_id AND activo
 ORDER BY id FOR UPDATE;

-- name: InsertarLotes :exec
INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, fecha_vencimiento, fisico, orden, activo, version)
SELECT l.id, @tenant_id::uuid, l.producto_id, l.establecimiento_id, l.codigo, l.fecha_ingreso, l.fecha_vencimiento, l.fisico,
       l.orden, l.activo, l.version
  FROM jsonb_to_recordset(@lotes::jsonb) AS l(id uuid, producto_id uuid, establecimiento_id uuid, codigo text, fecha_ingreso date,
       fecha_vencimiento date, fisico numeric, orden integer, activo boolean, version integer);

-- name: GuardarLotes :execrows
UPDATE lotes AS d
   SET codigo = l.codigo, fecha_vencimiento = l.fecha_vencimiento, fisico = l.fisico, reservado = l.reservado, orden = l.orden,
       activo = l.activo, version = l.version
  FROM jsonb_to_recordset(@lotes::jsonb) AS l(id uuid, codigo text, fecha_vencimiento date, fisico numeric, reservado numeric,
       orden integer, activo boolean, version integer)
 WHERE d.id = l.id;

-- name: GuardarExistencias :execrows
UPDATE existencias AS d
   SET fisico = e.fisico, reservado = e.reservado, costo_promedio = e.costo_promedio, version = e.version, actualizado_en = now()
  FROM jsonb_to_recordset(@existencias::jsonb) AS e(producto_id uuid, establecimiento_id uuid, fisico numeric, reservado numeric,
       costo_promedio numeric, version bigint)
 WHERE d.producto_id = e.producto_id AND d.establecimiento_id = e.establecimiento_id;

-- name: InsertarDocumento :exec
INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id, establecimiento_destino_id, guia, motivo_codigo, motivo,
       referencia_tipo, referencia_id, referencia_numero, recepcion_id, es_conteo_inicial, creado_por, creado_en)
VALUES (@id, @tenant_id, @tipo, @establecimiento_id, @establecimiento_destino_id, @guia, @motivo_codigo, @motivo,
       @referencia_tipo, @referencia_id, @referencia_numero, @recepcion_id, @es_conteo_inicial, @creado_por, @creado_en);

-- name: InsertarMovimientos :exec
INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, lote_id, cantidad_base, saldo_base,
       costo_unitario, costo_promedio_resultante, unidad_origen_id, cantidad_origen, factor, fecha_negocio, registrado_en)
SELECT m.id, @tenant_id::uuid, @documento_id::uuid, m.tipo, m.producto_id, m.establecimiento_id, m.lote_id, m.cantidad_base, m.saldo_base,
       m.costo_unitario, m.costo_promedio_resultante, m.unidad_origen_id, m.cantidad_origen, m.factor, @fecha_negocio::date, @registrado_en::timestamptz
  FROM jsonb_to_recordset(@movimientos::jsonb) AS m(id uuid, tipo text, producto_id uuid, establecimiento_id uuid, lote_id uuid,
       cantidad_base numeric, saldo_base numeric, costo_unitario numeric, costo_promedio_resultante numeric, unidad_origen_id uuid,
       cantidad_origen numeric, factor numeric);

-- Subgrafo GraphQL (07-inventario T8; H-INV-08). Corren en la transacción del tenant: RLS filtra. Con el módulo apagado
-- ninguna devuelve stock (R640); el kardex y las transferencias son histórico y se siguen viendo.
-- permitidos: los establecimientos del usuario (H-INV-11); NULL = todos.

-- name: InventarioPagina :many
SELECT * FROM inventario_stock
 WHERE establecimiento_id = @establecimiento_id
   AND (sqlc.narg(estado)::text IS NULL OR estado = sqlc.narg(estado))
   AND (sqlc.narg(categoria_id)::uuid IS NULL OR categoria_id = sqlc.narg(categoria_id))
   AND (sqlc.narg(marca_id)::uuid IS NULL OR marca_id = sqlc.narg(marca_id))
   AND texto_busqueda LIKE ALL ((SELECT patrones_busqueda(@palabras::text[]))::text[])
 ORDER BY nombre, codigo, producto_id LIMIT @limite OFFSET @desde;

-- name: ContarInventario :one
SELECT count(*) FROM inventario_stock
 WHERE establecimiento_id = @establecimiento_id
   AND (sqlc.narg(estado)::text IS NULL OR estado = sqlc.narg(estado))
   AND (sqlc.narg(categoria_id)::uuid IS NULL OR categoria_id = sqlc.narg(categoria_id))
   AND (sqlc.narg(marca_id)::uuid IS NULL OR marca_id = sqlc.narg(marca_id))
   AND texto_busqueda LIKE ALL ((SELECT patrones_busqueda(@palabras::text[]))::text[]);

-- name: ConteosPorEstado :one
SELECT count(*) AS todos, count(*) FILTER (WHERE estado = 'BAJO') AS bajo, count(*) FILTER (WHERE estado = 'AGOTADO') AS agotado
  FROM inventario_stock WHERE establecimiento_id = @establecimiento_id;

-- Lote del DataLoader de Producto.existencias: claves (producto, establecimiento) en JSON.
-- name: ExistenciasPorClave :many
SELECT e.producto_id, e.establecimiento_id, e.fisico, e.reservado, e.costo_promedio, e.version, p.stock_minimo
  FROM jsonb_to_recordset(@claves::jsonb) AS c(producto_id uuid, establecimiento_id uuid)
  JOIN existencias e ON e.producto_id = c.producto_id AND e.establecimiento_id = c.establecimiento_id
  LEFT JOIN r_productos p ON p.tenant_id = e.tenant_id AND p.id = e.producto_id
 WHERE @congeladas::boolean OR NOT EXISTS (SELECT 1 FROM estado_tenant WHERE estado = 'APAGADO');

-- name: ExistenciasDeProductos :many
SELECT e.producto_id, e.establecimiento_id, e.fisico, e.reservado, e.costo_promedio, e.version, p.stock_minimo
  FROM existencias e
  LEFT JOIN r_establecimientos t ON t.tenant_id = e.tenant_id AND t.id = e.establecimiento_id
  LEFT JOIN r_productos p ON p.tenant_id = e.tenant_id AND p.id = e.producto_id
 WHERE e.producto_id = ANY(@productos::uuid[]) AND NOT EXISTS (SELECT 1 FROM estado_tenant WHERE estado = 'APAGADO')
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR e.establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[]))
 ORDER BY t.codigo, e.establecimiento_id;

-- vigentes: solo los activos que no vencieron antes de hoy.
-- name: LotesDeExistencias :many
SELECT l.* FROM jsonb_to_recordset(@claves::jsonb) AS c(producto_id uuid, establecimiento_id uuid)
  JOIN lotes l ON l.producto_id = c.producto_id AND l.establecimiento_id = c.establecimiento_id
 WHERE (NOT @vigentes::boolean OR (l.activo AND (l.fecha_vencimiento IS NULL OR l.fecha_vencimiento >= @hoy::date)))
   AND NOT EXISTS (SELECT 1 FROM estado_tenant WHERE estado = 'APAGADO')
 ORDER BY l.orden, l.fecha_vencimiento NULLS LAST, l.id;

-- vence_desde y vence_hasta: la situación pedida; sin_vencimiento, si incluye los que no tienen fecha.
-- name: LotesPagina :many
SELECT * FROM lotes
 WHERE (sqlc.narg(establecimiento_id)::uuid IS NULL OR establecimiento_id = sqlc.narg(establecimiento_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(producto_id)::uuid IS NULL OR producto_id = sqlc.narg(producto_id))
   AND (sqlc.narg(activo)::boolean IS NULL OR activo = sqlc.narg(activo))
   AND (NOT @con_stock::boolean OR fisico > 0)
   AND ((fecha_vencimiento IS NULL AND @sin_vencimiento::boolean)
        OR (fecha_vencimiento >= COALESCE(sqlc.narg(vence_desde)::date, '-infinity') AND fecha_vencimiento <= COALESCE(sqlc.narg(vence_hasta)::date, 'infinity')))
   AND NOT EXISTS (SELECT 1 FROM estado_tenant WHERE estado = 'APAGADO')
 ORDER BY fecha_vencimiento NULLS LAST, codigo, id LIMIT @limite OFFSET @desde;

-- name: ContarLotes :one
SELECT count(*) FROM lotes
 WHERE (sqlc.narg(establecimiento_id)::uuid IS NULL OR establecimiento_id = sqlc.narg(establecimiento_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(producto_id)::uuid IS NULL OR producto_id = sqlc.narg(producto_id))
   AND (sqlc.narg(activo)::boolean IS NULL OR activo = sqlc.narg(activo))
   AND (NOT @con_stock::boolean OR fisico > 0)
   AND ((fecha_vencimiento IS NULL AND @sin_vencimiento::boolean)
        OR (fecha_vencimiento >= COALESCE(sqlc.narg(vence_desde)::date, '-infinity') AND fecha_vencimiento <= COALESCE(sqlc.narg(vence_hasta)::date, 'infinity')))
   AND NOT EXISTS (SELECT 1 FROM estado_tenant WHERE estado = 'APAGADO');

-- name: LotesPorIds :many
SELECT * FROM lotes WHERE id = ANY(@ids::uuid[]);

-- El rango de registrado_en descarta particiones: siempre va.
-- name: MovimientosPagina :many
SELECT * FROM movimientos
 WHERE registrado_en >= @registrado_desde AND registrado_en < @registrado_hasta
   AND (sqlc.narg(establecimiento_id)::uuid IS NULL OR establecimiento_id = sqlc.narg(establecimiento_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(producto_id)::uuid IS NULL OR producto_id = sqlc.narg(producto_id))
   AND (sqlc.narg(tipos)::text[] IS NULL OR tipo = ANY(sqlc.narg(tipos)::text[]))
 ORDER BY registrado_en DESC, id DESC LIMIT @limite OFFSET @desde;

-- name: ContarMovimientos :one
SELECT count(*) FROM movimientos
 WHERE registrado_en >= @registrado_desde AND registrado_en < @registrado_hasta
   AND (sqlc.narg(establecimiento_id)::uuid IS NULL OR establecimiento_id = sqlc.narg(establecimiento_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(producto_id)::uuid IS NULL OR producto_id = sqlc.narg(producto_id))
   AND (sqlc.narg(tipos)::text[] IS NULL OR tipo = ANY(sqlc.narg(tipos)::text[]));

-- Los movimientos llevan la hora de su documento: la igualdad descarta particiones.
-- name: MovimientosDeDocumentos :many
SELECT m.* FROM documentos_movimiento d
  JOIN movimientos m ON m.tenant_id = d.tenant_id AND m.documento_id = d.id AND m.registrado_en = d.creado_en
 WHERE d.id = ANY(@documentos::uuid[]) ORDER BY m.id;

-- name: DocumentosPorIds :many
SELECT * FROM documentos_movimiento WHERE id = ANY(@ids::uuid[]);

-- name: DocumentosDelDia :many
SELECT * FROM documentos_movimiento
 WHERE creado_en >= @creado_desde AND creado_en < @creado_hasta
   AND (establecimiento_id = @establecimiento_id OR (tipo = 'TRANSFERENCIA' AND establecimiento_destino_id = @establecimiento_id))
 ORDER BY creado_en DESC, id DESC LIMIT @limite OFFSET @desde;

-- name: ContarDocumentosDelDia :one
SELECT count(*) FROM documentos_movimiento
 WHERE creado_en >= @creado_desde AND creado_en < @creado_hasta
   AND (establecimiento_id = @establecimiento_id OR (tipo = 'TRANSFERENCIA' AND establecimiento_destino_id = @establecimiento_id));

-- name: TransferenciasPagina :many
SELECT * FROM documentos_movimiento
 WHERE tipo = 'TRANSFERENCIA' AND creado_en >= @creado_desde AND creado_en < @creado_hasta
   AND (sqlc.narg(establecimiento_id)::uuid IS NULL OR sqlc.narg(establecimiento_id) IN (establecimiento_id, establecimiento_destino_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[])
        OR establecimiento_destino_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(estado_guia)::text IS NULL OR guia->>'estado' = sqlc.narg(estado_guia))
 ORDER BY creado_en DESC, id DESC LIMIT @limite OFFSET @desde;

-- name: ContarTransferencias :one
SELECT count(*) FROM documentos_movimiento
 WHERE tipo = 'TRANSFERENCIA' AND creado_en >= @creado_desde AND creado_en < @creado_hasta
   AND (sqlc.narg(establecimiento_id)::uuid IS NULL OR sqlc.narg(establecimiento_id) IN (establecimiento_id, establecimiento_destino_id))
   AND (sqlc.narg(permitidos)::uuid[] IS NULL OR establecimiento_id = ANY(sqlc.narg(permitidos)::uuid[])
        OR establecimiento_destino_id = ANY(sqlc.narg(permitidos)::uuid[]))
   AND (sqlc.narg(estado_guia)::text IS NULL OR guia->>'estado' = sqlc.narg(estado_guia));

-- Avance del conteo inicial de los establecimientos activos.
-- name: AvanceConteoInicial :many
SELECT e.id, c.cerrado_en, COALESCE(p.contados, 0)::bigint AS contados, COALESCE(p.por_contar, 0)::bigint AS por_contar
  FROM r_establecimientos e
  LEFT JOIN conteo_inicial c ON c.tenant_id = e.tenant_id AND c.establecimiento_id = e.id
  LEFT JOIN (SELECT c.establecimiento_id, count(*) FILTER (WHERE NOT c.sin_contar) AS contados, count(*) FILTER (WHERE c.sin_contar) AS por_contar
               FROM conteo_inicial_productos((SELECT array_agg(id) FROM r_establecimientos WHERE activo)) AS c(establecimiento_id, producto_id, sin_contar, movido) GROUP BY c.establecimiento_id) p
         ON p.establecimiento_id = e.id
 WHERE e.activo ORDER BY e.codigo, e.id;

-- Los primeros de cada establecimiento activo y cuántos tiene.
-- name: AvisosPorEstablecimiento :many
SELECT a.establecimiento_id::uuid AS establecimiento_id, a.producto_id::uuid AS producto_id, a.sin_contar::boolean AS sin_contar, a.total::bigint AS total
  FROM (SELECT establecimiento_id, producto_id, sin_contar, count(*) OVER (PARTITION BY establecimiento_id) AS total,
               row_number() OVER (PARTITION BY establecimiento_id ORDER BY producto_id) AS n
          FROM conteo_inicial_productos((SELECT array_agg(id) FROM r_establecimientos WHERE activo)) AS c(establecimiento_id, producto_id, sin_contar, movido) WHERE sin_contar OR movido) a
 WHERE a.n <= @maximo::integer ORDER BY a.establecimiento_id, a.producto_id;

-- Réplicas de Catálogo y Organización. Corren en la transacción de la inbox, con el tenant del evento fijado.

-- Devuelve los que cambiaron: solo a esos se les reemplazan las unidades.
-- name: GuardarProductos :many
INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, marca_id, activo, version)
SELECT @tenant_id::uuid, p.id, p.codigo, p.nombre, p."controlaLotes", p."stockMinimo", p."categoriaId", p."marcaId", p.activo, p.version
  FROM jsonb_to_recordset(@productos::jsonb) AS p(id uuid, codigo text, nombre text, "controlaLotes" boolean,
       "stockMinimo" numeric, "categoriaId" uuid, "marcaId" uuid, activo boolean, version integer)
 ORDER BY p.id
ON CONFLICT (tenant_id, id) DO UPDATE
  SET codigo = EXCLUDED.codigo, nombre = EXCLUDED.nombre, controla_lotes = EXCLUDED.controla_lotes,
      stock_minimo = EXCLUDED.stock_minimo, categoria_id = EXCLUDED.categoria_id, marca_id = EXCLUDED.marca_id,
      activo = EXCLUDED.activo, version = EXCLUDED.version
WHERE r_productos.version < EXCLUDED.version
RETURNING id;

-- name: BorrarUnidades :exec
DELETE FROM r_producto_unidades WHERE producto_id = ANY(@productos::uuid[]);

-- name: InsertarUnidades :exec
INSERT INTO r_producto_unidades (tenant_id, producto_id, id, nombre, abreviatura, codigo_sunat, factor, es_base, activo)
SELECT @tenant_id::uuid, p.id, u.id, u.nombre, u.abreviatura, u."codigoUnidadSunat", u.factor, u."esBase", u.activo
  FROM jsonb_to_recordset(@productos::jsonb) AS p(id uuid, unidades jsonb)
 CROSS JOIN LATERAL jsonb_to_recordset(p.unidades) AS u(id uuid, nombre text, abreviatura text,
       "codigoUnidadSunat" text, factor numeric, "esBase" boolean, activo boolean)
 WHERE p.id = ANY(@cambiados::uuid[]);

-- name: GuardarEstablecimientos :exec
INSERT INTO r_establecimientos (tenant_id, id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version)
SELECT @tenant_id::uuid, e.id, e.codigo, e."codigoSunat", e.nombre, e.direccion, e.ubigeo, e."esAlmacen", e.activo, e.version
  FROM jsonb_to_recordset(@establecimientos::jsonb) AS e(id uuid, codigo text, "codigoSunat" text, nombre text,
       direccion text, ubigeo text, "esAlmacen" boolean, activo boolean, version integer)
 ORDER BY e.id
ON CONFLICT (tenant_id, id) DO UPDATE
  SET codigo = EXCLUDED.codigo, codigo_sunat = EXCLUDED.codigo_sunat, nombre = EXCLUDED.nombre,
      direccion = EXCLUDED.direccion, ubigeo = EXCLUDED.ubigeo, es_almacen = EXCLUDED.es_almacen,
      activo = EXCLUDED.activo, version = EXCLUDED.version
WHERE r_establecimientos.version < EXCLUDED.version;

-- Devuelve los que cambiaron: solo a esos se les reemplazan los establecimientos.
-- name: GuardarUsuarios :many
INSERT INTO r_usuarios (tenant_id, usuario_id, todos_establecimientos, activo, version)
SELECT @tenant_id::uuid, u."usuarioId", u."todosEstablecimientos", u.estado IN ('INVITADO', 'ACTIVO'), u.version
  FROM jsonb_to_recordset(@usuarios::jsonb) AS u("usuarioId" text, "todosEstablecimientos" boolean, estado text, version integer)
 ORDER BY u."usuarioId"
ON CONFLICT (tenant_id, usuario_id) DO UPDATE
  SET todos_establecimientos = EXCLUDED.todos_establecimientos, activo = EXCLUDED.activo, version = EXCLUDED.version
WHERE r_usuarios.version < EXCLUDED.version
RETURNING usuario_id;

-- name: BorrarUsuarioEstablecimientos :exec
DELETE FROM r_usuario_establecimientos WHERE usuario_id = ANY(@usuarios::text[]);

-- name: InsertarUsuarioEstablecimientos :exec
INSERT INTO r_usuario_establecimientos (tenant_id, usuario_id, establecimiento_id)
SELECT DISTINCT @tenant_id::uuid, u."usuarioId", e.id::uuid
  FROM jsonb_to_recordset(@usuarios::jsonb) AS u("usuarioId" text, "establecimientoIds" jsonb)
 CROSS JOIN LATERAL jsonb_array_elements_text(u."establecimientoIds") AS e(id)
 WHERE u."usuarioId" = ANY(@cambiados::text[]);

-- Un tenant nuevo con el módulo encendido empieza INICIALIZANDO; también al reactivarlo (H-INV-09).
-- Un snapshot no dice si hubo una reactivación: si el módulo sigue encendido no toca nada, ni la versión, para que
-- los eventos pendientes de apagado y encendido se apliquen igual.
-- name: GuardarModulo :execrows
INSERT INTO estado_tenant AS e (tenant_id, modulo_on, estado, modulo_version)
VALUES (@tenant_id, @modulo_on, CASE WHEN @modulo_on THEN 'INICIALIZANDO' ELSE 'APAGADO' END, @modulo_version)
ON CONFLICT (tenant_id) DO UPDATE
  SET modulo_on = EXCLUDED.modulo_on,
      modulo_version = EXCLUDED.modulo_version,
      estado = CASE WHEN EXCLUDED.modulo_on AND e.modulo_on AND NOT @requiere_ajuste::boolean THEN e.estado
                    ELSE EXCLUDED.estado END,
      version = e.version + CASE WHEN EXCLUDED.modulo_on AND e.modulo_on AND NOT @requiere_ajuste::boolean THEN 0
                                 WHEN e.estado = EXCLUDED.estado THEN 0 ELSE 1 END
WHERE e.modulo_version < EXCLUDED.modulo_version
  AND NOT (@es_snapshot::boolean AND e.modulo_on AND EXCLUDED.modulo_on);

-- Después de GuardarModulo, que ya creó la fila.
-- name: GuardarFacturacion :exec
UPDATE estado_tenant SET facturacion_on = @facturacion_on, facturacion_version = @modulo_version
 WHERE facturacion_version < @modulo_version;

-- name: CrearParticionMovimientos :one
SELECT crear_particion_movimientos(@mes::date)::boolean AS creada;

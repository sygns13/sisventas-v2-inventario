-- Lecturas del subgrafo GraphQL y del gRPC interno (07-inventario T8; design §4.2 y §4.3).

-- +goose Up

-- Búsqueda por palabras, sin tildes ni mayúsculas, igual que en Catálogo (R346, R347): con RLS un índice GIN no se usa.
CREATE EXTENSION IF NOT EXISTS unaccent;

-- unaccent() es STABLE (depende del diccionario): con el diccionario fijo se puede usar en una columna generada.
-- +goose StatementBegin
CREATE FUNCTION normalizar_busqueda(texto text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $fn$ SELECT lower(public.unaccent('public.unaccent'::regdictionary, texto)) $fn$;
-- +goose StatementEnd

-- Un patrón LIKE "%palabra%" por palabra, con los comodines escapados. Sin palabras: '{}', y LIKE ALL da true.
-- +goose StatementBegin
CREATE FUNCTION patrones_busqueda(palabras text[]) RETURNS text[]
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $fn$
  SELECT coalesce(array_agg('%' || regexp_replace(public.normalizar_busqueda(p), '([\\%_])', '\\\1', 'g') || '%'), '{}')
    FROM unnest(palabras) AS p
$fn$;
-- +goose StatementEnd

ALTER TABLE r_productos ADD COLUMN texto_busqueda text NOT NULL
  GENERATED ALWAYS AS (normalizar_busqueda(codigo || ' ' || nombre)) STORED;

-- Lo que muestra la pantalla de Inventario: cada producto en cada establecimiento, aunque nunca haya tenido stock; los
-- inactivos, solo si les queda. Vacía con el módulo apagado (R640). security_invoker: rige el RLS de quien consulta.
-- OFFSET 0: cada producto busca su existencia por la clave completa. Sin él, con estadísticas viejas (una carga masiva) el
-- plan genérico recorría todas las del establecimiento por cada producto: más de 25 s con 20 000.
CREATE VIEW inventario_stock WITH (security_invoker = true) AS
SELECT t.id AS establecimiento_id, p.id AS producto_id, p.codigo, p.nombre, p.texto_busqueda, p.categoria_id, p.marca_id,
       p.stock_minimo AS minimo, COALESCE(e.fisico, 0) AS fisico, COALESCE(e.reservado, 0) AS reservado, e.costo_promedio,
       COALESCE(e.version, 0) AS version,
       CASE WHEN COALESCE(e.disponible, 0) <= 0 THEN 'AGOTADO'
            WHEN e.disponible <= p.stock_minimo THEN 'BAJO'
            ELSE 'OK' END AS estado
  FROM r_establecimientos t
  JOIN r_productos p ON p.tenant_id = t.tenant_id
  LEFT JOIN LATERAL (SELECT x.fisico, x.reservado, x.disponible, x.costo_promedio, x.version FROM existencias x
                      WHERE x.tenant_id = p.tenant_id AND x.producto_id = p.id AND x.establecimiento_id = t.id OFFSET 0) e ON true
 WHERE (p.activo OR e.fisico > 0)
   AND NOT EXISTS (SELECT 1 FROM estado_tenant s WHERE s.tenant_id = t.tenant_id AND s.estado = 'APAGADO');

-- Conteo inicial por producto: si falta contarlo y si se movió después, según los eventos omitidos. Un producto con
-- varios lotes vale por el que se contó antes; la segunda parte de conteos son los que se contaron y quedaron en 0.
-- +goose StatementBegin
CREATE FUNCTION conteo_inicial_productos(establecimientos uuid[])
RETURNS TABLE (establecimiento_id uuid, producto_id uuid, sin_contar boolean, movido boolean)
LANGUAGE sql STABLE
SET search_path = pg_catalog, public
AS $fn$
WITH tenencias AS (
  SELECT e.establecimiento_id, e.producto_id, l.id AS lote_id
    FROM existencias e
    LEFT JOIN lotes l ON l.tenant_id = e.tenant_id AND l.producto_id = e.producto_id AND l.establecimiento_id = e.establecimiento_id AND l.fisico > 0
   WHERE e.fisico > 0 AND e.establecimiento_id = ANY(establecimientos)
), conteos AS (
  SELECT t.establecimiento_id, t.producto_id, bool_or(c.contado_en IS NULL) AS sin_contar, min(c.contado_en) AS desde
    FROM tenencias t
    LEFT JOIN conteo_inicial_lineas c ON c.establecimiento_id = t.establecimiento_id AND c.producto_id = t.producto_id
                                     AND c.lote_id IS NOT DISTINCT FROM t.lote_id
   GROUP BY t.establecimiento_id, t.producto_id
  UNION ALL
  SELECT c.establecimiento_id, c.producto_id, false, max(c.contado_en)
    FROM conteo_inicial_lineas c
   WHERE c.establecimiento_id = ANY(establecimientos)
     AND NOT EXISTS (SELECT 1 FROM tenencias t WHERE t.establecimiento_id = c.establecimiento_id AND t.producto_id = c.producto_id)
   GROUP BY c.establecimiento_id, c.producto_id
), omitidos AS (
  SELECT o.establecimiento_id, p.producto_id, max(o.recibido_en) AS ultimo
    FROM eventos_omitidos o
   CROSS JOIN LATERAL unnest(o.productos) AS p(producto_id)
   WHERE o.establecimiento_id = ANY(establecimientos) AND o.productos IS NOT NULL
     AND o.recibido_en > (SELECT min(contado_en) FROM conteo_inicial_lineas)
   GROUP BY o.establecimiento_id, p.producto_id
)
SELECT c.establecimiento_id, c.producto_id, c.sin_contar, COALESCE(o.ultimo > c.desde, false)
  FROM conteos c
  LEFT JOIN omitidos o ON o.establecimiento_id = c.establecimiento_id AND o.producto_id = c.producto_id
$fn$;
-- +goose StatementEnd

-- Por el mismo motivo, ningún índice de existencias por establecimiento sin el producto.
CREATE INDEX existencias_por_establecimiento ON existencias (tenant_id, establecimiento_id, producto_id);
DROP INDEX existencias_establecimiento;

-- Kardex de toda la empresa por fecha (consulta sin producto ni establecimiento, e InventarioSnapshot).
CREATE INDEX movimientos_registro ON movimientos (tenant_id, registrado_en, id);
-- Unidades con movimientos (CAT-R7).
CREATE INDEX movimientos_unidad ON movimientos (tenant_id, unidad_origen_id) WHERE unidad_origen_id IS NOT NULL;
CREATE INDEX documentos_transferencias ON documentos_movimiento (tenant_id, creado_en) WHERE tipo = 'TRANSFERENCIA';

-- Las empresas conocidas, para SolicitarSnapshots. inventario_app solo ve la suya: corre como el owner y devuelve solo
-- los ids. RLS está forzada también para el owner; la política le deja leer la tabla (como dueño ya podía desactivar RLS).
-- +goose StatementBegin
DO $$
BEGIN
  EXECUTE format('CREATE POLICY lectura_owner ON estado_tenant FOR SELECT TO %I USING (true)', current_user);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION inventario_tenants() RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public
AS $fn$ SELECT tenant_id FROM public.estado_tenant ORDER BY 1 $fn$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION inventario_tenants() FROM PUBLIC;

-- +goose StatementBegin
DO $$
DECLARE app text := current_database() || '_app';
BEGIN
  EXECUTE format('GRANT EXECUTE ON FUNCTION inventario_tenants() TO %I', app);
  EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON inventario_stock FROM %I', app);
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION inventario_tenants();
DROP POLICY lectura_owner ON estado_tenant;
CREATE INDEX existencias_establecimiento ON existencias (tenant_id, establecimiento_id);
DROP INDEX existencias_por_establecimiento;
DROP INDEX documentos_transferencias;
DROP INDEX movimientos_unidad;
DROP INDEX movimientos_registro;
DROP FUNCTION conteo_inicial_productos(uuid[]);
DROP VIEW inventario_stock;
ALTER TABLE r_productos DROP COLUMN texto_busqueda;
DROP FUNCTION patrones_busqueda(text[]);
DROP FUNCTION normalizar_busqueda(text);
DROP EXTENSION IF EXISTS unaccent;

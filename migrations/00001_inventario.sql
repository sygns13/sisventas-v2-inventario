-- Esquema de Inventario (07-inventario design §2; ADR-005, ADR-012, ADR-013).
-- Las tablas de plataforma (outbox, inbox, idempotencia, plataforma.habilitar_rls) las aplica antes
-- datos.Migrate desde libs-go (historial aparte). El rol _app recibe DML por los privilegios por defecto
-- del owner: al final se recorta el kardex (solo alta). Las FK son compuestas con tenant_id: una FK simple
-- no respeta RLS.

-- +goose Up

-- Cantidades en unidad base (INV-R1). INV-R2 lo garantizan los CHECK.
CREATE TABLE existencias (
  tenant_id          uuid NOT NULL,
  producto_id        uuid NOT NULL,
  establecimiento_id uuid NOT NULL,
  fisico             numeric(18,6) NOT NULL DEFAULT 0,
  reservado          numeric(18,6) NOT NULL DEFAULT 0,
  disponible         numeric(18,6) GENERATED ALWAYS AS (fisico - reservado) STORED,
  costo_promedio     numeric(18,6) CHECK (costo_promedio >= 0),
  version            bigint NOT NULL DEFAULT 0,
  actualizado_en     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, producto_id, establecimiento_id),
  CONSTRAINT existencias_fisico CHECK (fisico >= 0),
  CONSTRAINT existencias_reservado CHECK (reservado >= 0),
  CONSTRAINT existencias_reservado_fisico CHECK (reservado <= fisico)
);
CREATE INDEX existencias_establecimiento ON existencias (tenant_id, establecimiento_id);
SELECT plataforma.habilitar_rls('existencias');

CREATE TABLE lotes (
  id                 uuid PRIMARY KEY,
  tenant_id          uuid NOT NULL,
  producto_id        uuid NOT NULL,
  establecimiento_id uuid NOT NULL,
  codigo             text NOT NULL CHECK (codigo <> ''),
  fecha_ingreso      date NOT NULL,
  fecha_vencimiento  date,
  fisico             numeric(18,6) NOT NULL DEFAULT 0,
  reservado          numeric(18,6) NOT NULL DEFAULT 0,
  orden              integer NOT NULL,
  activo             boolean NOT NULL DEFAULT true,
  version            integer NOT NULL DEFAULT 1 CHECK (version >= 1),     -- concurrencia optimista (ETag)
  origen             text,
  legacy_id          integer,
  UNIQUE (tenant_id, id),                                                 -- destino de FK compuestas
  CONSTRAINT lotes_fisico CHECK (fisico >= 0),
  CONSTRAINT lotes_reservado CHECK (reservado >= 0),
  CONSTRAINT lotes_reservado_fisico CHECK (reservado <= fisico)
);
CREATE UNIQUE INDEX lotes_codigo ON lotes (tenant_id, producto_id, establecimiento_id, lower(codigo));
CREATE INDEX lotes_seleccion ON lotes (tenant_id, producto_id, establecimiento_id, orden, fecha_vencimiento NULLS LAST)
  WHERE activo AND fisico > reservado;
SELECT plataforma.habilitar_rls('lotes');

CREATE TABLE reservas (
  id        uuid PRIMARY KEY,
  tenant_id uuid NOT NULL,
  venta_id  uuid NOT NULL,
  estado    text NOT NULL CHECK (estado IN ('VIGENTE', 'CONSUMIDA', 'LIBERADA')),
  expira_en timestamptz NOT NULL,
  creado_en timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, venta_id)
);
CREATE INDEX reservas_vencer ON reservas (expira_en) WHERE estado = 'VIGENTE';
SELECT plataforma.habilitar_rls('reservas');

-- Una línea de la venta puede tomar varios lotes; sin lote, lote_id es NULL.
CREATE TABLE reserva_lineas (
  reserva_id         uuid NOT NULL,
  tenant_id          uuid NOT NULL,
  linea_id           text NOT NULL,
  producto_id        uuid NOT NULL,
  establecimiento_id uuid NOT NULL,
  lote_id            uuid,
  cantidad_base      numeric(18,6) NOT NULL CHECK (cantidad_base > 0),
  CONSTRAINT reserva_lineas_unica UNIQUE NULLS NOT DISTINCT (reserva_id, linea_id, lote_id),
  FOREIGN KEY (tenant_id, reserva_id) REFERENCES reservas (tenant_id, id),
  FOREIGN KEY (tenant_id, lote_id) REFERENCES lotes (tenant_id, id)
);
CREATE INDEX reserva_lineas_producto ON reserva_lineas (tenant_id, producto_id);
SELECT plataforma.habilitar_rls('reserva_lineas');

CREATE TABLE documentos_movimiento (
  id                         uuid PRIMARY KEY,
  tenant_id                  uuid NOT NULL,
  tipo                       text NOT NULL CHECK (tipo IN
    ('RETIRO', 'INGRESO_LIBRE', 'AJUSTE', 'TRANSFERENCIA', 'VENTA', 'COMPRA', 'REVERSION', 'INICIAL')),
  establecimiento_id         uuid NOT NULL,
  establecimiento_destino_id uuid,
  motivo_codigo              text,
  motivo                     text,
  referencia_tipo            text,
  referencia_id              text,
  es_conteo_inicial          boolean NOT NULL DEFAULT false,
  guia                       jsonb CHECK (jsonb_typeof(guia) = 'object'),  -- H-INV-06; NULL = sin guía
  origen                     text NOT NULL DEFAULT 'V2' CHECK (origen IN ('V2', 'LEGADO')),   -- design §8
  creado_por                 text,                                         -- sub del usuario; NULL = un evento
  creado_en                  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  CONSTRAINT documentos_destino CHECK ((tipo = 'TRANSFERENCIA') = (establecimiento_destino_id IS NOT NULL)
    AND establecimiento_destino_id IS DISTINCT FROM establecimiento_id),
  CONSTRAINT documentos_guia CHECK (guia IS NULL OR tipo = 'TRANSFERENCIA'),
  CHECK ((referencia_tipo IS NULL) = (referencia_id IS NULL))
);
CREATE INDEX documentos_dia ON documentos_movimiento (tenant_id, establecimiento_id, creado_en);
CREATE INDEX documentos_referencia ON documentos_movimiento (tenant_id, referencia_tipo, referencia_id)
  WHERE referencia_id IS NOT NULL;
SELECT plataforma.habilitar_rls('documentos_movimiento');

-- Kardex (INV-R3): solo alta. Particiones mensuales por registrado_en (UTC); la clave primaria debe incluir la
-- columna de la partición. Las crea crear_particion_movimientos (abajo).
CREATE TABLE movimientos (
  id                        uuid NOT NULL,
  tenant_id                 uuid NOT NULL,
  documento_id              uuid NOT NULL,
  tipo                      text NOT NULL CHECK (tipo IN
    ('SALIDA_VENTA', 'INGRESO_COMPRA', 'RETIRO', 'INGRESO_LIBRE', 'AJUSTE', 'TRANSFERENCIA_SALIDA',
     'TRANSFERENCIA_INGRESO', 'REVERSION_VENTA', 'REVERSION_COMPRA', 'INICIAL', 'FALTANTE_VENTA')),
  producto_id               uuid NOT NULL,
  establecimiento_id        uuid NOT NULL,
  lote_id                   uuid,
  cantidad_base             numeric(18,6) NOT NULL CHECK (cantidad_base <> 0),   -- con signo
  saldo_base                numeric(18,6) NOT NULL,                              -- físico después del movimiento
  costo_unitario            numeric(18,6) CHECK (costo_unitario >= 0),
  costo_promedio_resultante numeric(18,6) CHECK (costo_promedio_resultante >= 0),
  unidad_origen_id          uuid,                                                -- ProductoUnidad.id de Catálogo
  cantidad_origen           numeric(18,6),
  factor                    numeric(18,6),
  fecha_negocio             date NOT NULL,                                       -- America/Lima (INV-R8)
  registrado_en             timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id, registrado_en),
  FOREIGN KEY (tenant_id, documento_id) REFERENCES documentos_movimiento (tenant_id, id),
  FOREIGN KEY (tenant_id, lote_id) REFERENCES lotes (tenant_id, id),
  CHECK (num_nonnulls(unidad_origen_id, cantidad_origen, factor) IN (0, 3))
) PARTITION BY RANGE (registrado_en);
CREATE INDEX movimientos_kardex ON movimientos (tenant_id, producto_id, establecimiento_id, registrado_en);
CREATE INDEX movimientos_fecha ON movimientos (tenant_id, establecimiento_id, registrado_en);
CREATE INDEX movimientos_documento ON movimientos (tenant_id, documento_id);
SELECT plataforma.habilitar_rls('movimientos');

-- Red de seguridad: sin la partición del mes, un movimiento cae aquí en vez de fallar. Con filas de un mes aquí,
-- la partición de ese mes ya no se puede crear: el job lo registra como error.
CREATE TABLE movimientos_default PARTITION OF movimientos DEFAULT;
SELECT plataforma.habilitar_rls('movimientos_default');

CREATE TABLE costos_reposicion (
  tenant_id          uuid NOT NULL,
  producto_id        uuid NOT NULL,
  producto_unidad_id uuid NOT NULL,
  costo              numeric(18,6) NOT NULL CHECK (costo >= 0),
  actualizado_en     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, producto_unidad_id)
);
SELECT plataforma.habilitar_rls('costos_reposicion');

-- Estado del inventario del tenant (H-INV-09, ADR-014). version: la de EstadoInventarioActualizado.
-- modulo_version: la de los módulos en Organización, para descartar eventos viejos.
CREATE TABLE estado_tenant (
  tenant_id      uuid PRIMARY KEY,
  modulo_on      boolean NOT NULL,
  estado         text NOT NULL CHECK (estado IN ('ACTIVO', 'APAGADO', 'INICIALIZANDO')),
  version        integer NOT NULL DEFAULT 1 CHECK (version >= 1),
  modulo_version integer NOT NULL CHECK (modulo_version >= 1),
  CONSTRAINT estado_tenant_apagado CHECK (modulo_on = (estado <> 'APAGADO'))
);
SELECT plataforma.habilitar_rls('estado_tenant');

CREATE TABLE conteo_inicial (
  tenant_id          uuid NOT NULL,
  establecimiento_id uuid NOT NULL,
  cerrado            boolean NOT NULL DEFAULT false,
  PRIMARY KEY (tenant_id, establecimiento_id)
);
SELECT plataforma.habilitar_rls('conteo_inicial');

-- Eventos recibidos con el módulo apagado (auditoría, H-INV-09).
CREATE TABLE eventos_omitidos (
  event_id    uuid PRIMARY KEY,
  tenant_id   uuid NOT NULL,
  tipo        text NOT NULL,
  recibido_en timestamptz NOT NULL DEFAULT now()
);
SELECT plataforma.habilitar_rls('eventos_omitidos');

-- ---------------------------------------------------------------- particiones del kardex
-- _app no tiene DDL: el job llama a esta función, que corre como el owner. Crea la partición del mes de «mes» (UTC)
-- si falta; devuelve si la creó. La tabla se arma aparte y se adjunta: el bloqueo dura solo el ATTACH, y lock_timeout
-- evita que el job encole a las ventas detrás de él. A una partición solo se llega por la tabla padre (sin privilegios para _app y con RLS).
-- +goose StatementBegin
CREATE FUNCTION crear_particion_movimientos(mes date) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET lock_timeout = '5s'
AS $fn$
DECLARE
  inicio date := date_trunc('month', mes)::date;
  fin    date := (date_trunc('month', mes) + interval '1 month')::date;
  tabla  text := 'movimientos_' || to_char(mes, 'YYYY_MM');
BEGIN
  IF mes IS NULL OR mes < DATE '2015-01-01' OR mes > current_date + interval '13 months' THEN
    RAISE EXCEPTION 'mes fuera de rango: %', mes USING ERRCODE = 'invalid_parameter_value';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('crear_particion_movimientos'));
  IF to_regclass('public.' || tabla) IS NOT NULL THEN
    RETURN false;
  END IF;
  EXECUTE format('CREATE TABLE public.%I (LIKE public.movimientos INCLUDING DEFAULTS INCLUDING CONSTRAINTS)', tabla);
  PERFORM plataforma.habilitar_rls(format('public.%I', tabla)::regclass);
  EXECUTE format('REVOKE ALL ON public.%I FROM %I', tabla, current_database() || '_app');
  EXECUTE format('ALTER TABLE public.movimientos ATTACH PARTITION public.%I FOR VALUES FROM (%L) TO (%L)',
                 tabla, inicio::text || ' 00:00:00+00', fin::text || ' 00:00:00+00');
  RETURN true;
END
$fn$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION crear_particion_movimientos(date) FROM PUBLIC;

-- ---------------------------------------------------------------- privilegios
-- +goose StatementBegin
DO $$
DECLARE
  app text := current_database() || '_app';
BEGIN
  EXECUTE format('GRANT EXECUTE ON FUNCTION crear_particion_movimientos(date) TO %I', app);
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON movimientos FROM %I', app);
  EXECUTE format('REVOKE ALL ON movimientos_default FROM %I', app);
  EXECUTE format('REVOKE DELETE, TRUNCATE ON documentos_movimiento FROM %I', app);
END
$$;
-- +goose StatementEnd

-- El mes actual y los tres siguientes; después, el job.
SELECT crear_particion_movimientos((date_trunc('month', now() AT TIME ZONE 'UTC') + make_interval(months => n))::date)
  FROM generate_series(0, 3) AS n;

-- +goose Down
DROP TABLE eventos_omitidos;
DROP TABLE conteo_inicial;
DROP TABLE estado_tenant;
DROP TABLE costos_reposicion;
DROP TABLE movimientos;
DROP FUNCTION crear_particion_movimientos(date);
DROP TABLE documentos_movimiento;
DROP TABLE reserva_lineas;
DROP TABLE reservas;
DROP TABLE lotes;
DROP TABLE existencias;

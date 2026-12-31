-- Saga de venta (07-inventario T4; H-INV-01, H-INV-02, ADR-011).

-- +goose Up

-- Una reserva por intento (R607): Ventas reenvía VentaPorConfirmar si la reserva expiró. Solo una por venta sin
-- liberar. La última fila de una venta es su estado en Inventario: CONSUMIDA = ya se descontó; LIBERADA por ANULADA =
-- la venta se anuló y ya no se reserva ni se descuenta, aunque su confirmación llegue después.
ALTER TABLE reservas DROP CONSTRAINT reservas_tenant_id_venta_id_key;
CREATE UNIQUE INDEX reservas_venta_sin_liberar ON reservas (tenant_id, venta_id) WHERE estado <> 'LIBERADA';
CREATE INDEX reservas_venta ON reservas (tenant_id, venta_id, creado_en);
ALTER TABLE reservas
  ADD COLUMN motivo_liberacion text CHECK (motivo_liberacion IN ('EXPIRADA', 'ANULADA')),
  ADD CONSTRAINT reservas_liberada CHECK ((estado = 'LIBERADA') = (motivo_liberacion IS NOT NULL));

-- Número visible de la referencia (R614): F001-00000412.
ALTER TABLE documentos_movimiento
  ADD COLUMN referencia_numero text,
  ADD CONSTRAINT documentos_referencia_numero CHECK (referencia_numero IS NULL OR referencia_id IS NOT NULL);
-- Una venta se descuenta y se reingresa una sola vez, pase lo que pase con los eventos.
CREATE UNIQUE INDEX documentos_venta ON documentos_movimiento (tenant_id, referencia_id, tipo)
  WHERE referencia_tipo = 'VENTA' AND tipo IN ('VENTA', 'REVERSION');

-- El job de expiración recorre todas las empresas y RLS deja ver a _app solo la fijada: estas funciones corren como el
-- owner y devuelven solo ids o un conteo; cada reserva se libera después en la transacción de su empresa. La política
-- deja al owner leer la tabla (como dueño ya podía desactivar RLS: no gana privilegios).
-- +goose StatementBegin
DO $$
BEGIN
  EXECUTE format('CREATE POLICY lectura_owner ON reservas FOR SELECT TO %I USING (true)', current_user);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION inventario_reservas_vencidas(hasta timestamptz, maximo integer) RETURNS TABLE (tenant_id uuid, id uuid)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public
AS $fn$
  SELECT r.tenant_id, r.id FROM public.reservas r WHERE r.estado = 'VIGENTE' AND r.expira_en <= hasta ORDER BY r.expira_en LIMIT maximo
$fn$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION inventario_reservas_vigentes() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public
AS $fn$
  SELECT count(*) FROM public.reservas WHERE estado = 'VIGENTE'
$fn$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION inventario_reservas_vencidas(timestamptz, integer), inventario_reservas_vigentes() FROM PUBLIC;

-- +goose StatementBegin
DO $$
BEGIN
  EXECUTE format('GRANT EXECUTE ON FUNCTION inventario_reservas_vencidas(timestamptz, integer), inventario_reservas_vigentes() TO %I',
    current_database() || '_app');
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION inventario_reservas_vigentes();
DROP FUNCTION inventario_reservas_vencidas(timestamptz, integer);
DROP POLICY lectura_owner ON reservas;
DROP INDEX documentos_venta;
ALTER TABLE documentos_movimiento DROP CONSTRAINT documentos_referencia_numero, DROP COLUMN referencia_numero;
ALTER TABLE reservas DROP CONSTRAINT reservas_liberada, DROP COLUMN motivo_liberacion;
DROP INDEX reservas_venta;
DROP INDEX reservas_venta_sin_liberar;
ALTER TABLE reservas ADD UNIQUE (tenant_id, venta_id);

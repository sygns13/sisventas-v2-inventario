// Integración con PostgreSQL en Testcontainers (libs-go/testkit): esquema de
// Inventario, RLS entre tenants (también en las particiones), los CHECK de
// INV-R2, privilegios por rol y reversibilidad de las migraciones
// (07-inventario T2). Se omite con -short.
package integracion_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	"github.com/sygns13/sisventas-v2-inventario/internal/particiones"
	"github.com/sygns13/sisventas-v2-inventario/migrations"
)

const (
	codFK    = "23503"
	codCheck = "23514"
)

// tablaTenant: tabla de negocio con tenant_id, cómo sembrar una fila y cómo
// modificarla.
type tablaTenant struct {
	nombre     string
	sembrar    string // ver sql()
	actualizar string // SET … (sin WHERE)
	sinUpdate  bool   // la app no puede UPDATE (kardex)
	sinDelete  bool   // la app no puede DELETE
}

// En orden de FK. {T} = tenant; {PRO}, {EST}, {LOT}, {RES}, {DOC}… = ids por tenant.
var tablasTenant = []tablaTenant{
	{nombre: "existencias", actualizar: "fisico = 99",
		sembrar: `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, reservado) VALUES ('{T}', '{PRO}', '{EST}', 10, 4)`},
	{nombre: "lotes", actualizar: "fisico = 99",
		sembrar: `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, fisico, reservado, orden)
		          VALUES ('{LOT}', '{T}', '{PRO}', '{EST}', 'L-1', '2026-12-01', 10, 4, 1)`},
	{nombre: "reservas", actualizar: "estado = 'LIBERADA', motivo_liberacion = 'ANULADA'",
		sembrar: `INSERT INTO reservas (id, tenant_id, venta_id, estado, expira_en) VALUES ('{RES}', '{T}', '{VEN}', 'VIGENTE', now())`},
	{nombre: "reserva_lineas", actualizar: "cantidad_base = 9",
		sembrar: `INSERT INTO reserva_lineas (reserva_id, tenant_id, linea_id, producto_id, establecimiento_id, cantidad_base)
		          VALUES ('{RES}', '{T}', '1', '{PRO}', '{EST}', 4)`},
	{nombre: "documentos_movimiento", actualizar: "motivo = 'X'", sinDelete: true,
		sembrar: `INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id) VALUES ('{DOC}', '{T}', 'RETIRO', '{EST}')`},
	{nombre: "movimientos", actualizar: "saldo_base = 9", sinUpdate: true, sinDelete: true,
		sembrar: `INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, cantidad_base, saldo_base, fecha_negocio)
		          VALUES (gen_random_uuid(), '{T}', '{DOC}', 'RETIRO', '{PRO}', '{EST}', -2, 8, current_date)`},
	{nombre: "costos_reposicion", actualizar: "costo = 9",
		sembrar: `INSERT INTO costos_reposicion (tenant_id, producto_id, producto_unidad_id, costo) VALUES ('{T}', '{PRO}', '{UNI}', 3.5)`},
	{nombre: "estado_tenant", actualizar: "version = 9",
		sembrar: `INSERT INTO estado_tenant (tenant_id, modulo_on, estado, modulo_version) VALUES ('{T}', true, 'INICIALIZANDO', 1)`},
	{nombre: "conteo_inicial", actualizar: "cerrado_por = 'X'",
		sembrar: `INSERT INTO conteo_inicial (tenant_id, establecimiento_id) VALUES ('{T}', '{EST}')`},
	{nombre: "conteo_inicial_lineas", actualizar: "contado_en = now()",
		sembrar: `INSERT INTO conteo_inicial_lineas (tenant_id, establecimiento_id, producto_id, contado_en) VALUES ('{T}', '{EST}', '{PRO}', now())`},
	{nombre: "eventos_omitidos", actualizar: "tipo = 'X'",
		sembrar: `INSERT INTO eventos_omitidos (event_id, tenant_id, tipo) VALUES ('{VEN}', '{T}', 'x')`},
	{nombre: "r_productos", actualizar: "nombre = 'X'",
		sembrar: `INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, categoria_id, activo, version)
		          VALUES ('{T}', '{PRO}', 'P1', 'Papel', false, '{CAT}', true, 1)`},
	{nombre: "r_producto_unidades", actualizar: "nombre = 'X'",
		sembrar: `INSERT INTO r_producto_unidades (tenant_id, id, producto_id, nombre, abreviatura, codigo_sunat, factor, es_base, activo)
		          VALUES ('{T}', '{UNI}', '{PRO}', 'Unidad', 'UND', 'NIU', 1, true, true)`},
	{nombre: "r_establecimientos", actualizar: "nombre = 'X'",
		sembrar: `INSERT INTO r_establecimientos (tenant_id, id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version)
		          VALUES ('{T}', '{EST}', 'P01', '0000', 'Principal', 'Av. 1', '020101', true, true, 1)`},
	{nombre: "r_usuarios", actualizar: "todos_establecimientos = true",
		sembrar: `INSERT INTO r_usuarios (tenant_id, usuario_id, todos_establecimientos, activo, version) VALUES ('{T}', '{USU}', false, true, 1)`},
	{nombre: "r_usuario_establecimientos", actualizar: "establecimiento_id = gen_random_uuid()",
		sembrar: `INSERT INTO r_usuario_establecimientos (tenant_id, usuario_id, establecimiento_id) VALUES ('{T}', '{USU}', '{EST}')`},
}

// id determinista de una entidad ("LOT", "PRO"…) de un tenant.
func id(t uuid.UUID, entidad string) string { return uuid.NewSHA1(t, []byte(entidad)).String() }

// sql reemplaza los marcadores con los ids del tenant (constantes de prueba).
func sql(tid uuid.UUID, s string) string {
	r := []string{"{T}", tid.String()}
	for _, e := range []string{"PRO", "EST", "LOT", "RES", "VEN", "DOC", "UNI", "CAT", "USU"} {
		r = append(r, "{"+e+"}", id(tid, e))
	}
	return strings.NewReplacer(r...).Replace(s)
}

type entorno struct {
	bd  *testkit.BD
	app *pgxpool.Pool
}

func nuevoEntorno(t *testing.T) entorno {
	t.Helper()
	bd := testkit.Postgres(t).BD(t)
	bd.Migrar(t, migrations.FS)
	return entorno{bd: bd, app: testkit.Pool(t, bd.App)}
}

// enTenant ejecuta fn con la app (inventario_app) en una tx del tenant.
func (e entorno) enTenant(ctx context.Context, tid uuid.UUID, fn func(tx pgx.Tx) error) error {
	return datos.InTenantTx(tenant.With(ctx, tid), e.app, fn)
}

// exec ejecuta una sentencia (con marcadores del tenant) y devuelve las filas afectadas.
func (e entorno) exec(ctx context.Context, tid uuid.UUID, s string, args ...any) (n int64, err error) {
	err = e.enTenant(ctx, tid, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql(tid, s), args...)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// sembrar crea una fila por tabla para cada tenant, con el rol de la app.
func (e entorno) sembrar(t *testing.T, tenants ...uuid.UUID) {
	t.Helper()
	for _, tid := range tenants {
		for _, tb := range tablasTenant {
			if _, err := e.exec(t.Context(), tid, tb.sembrar); err != nil {
				t.Fatalf("sembrar %s (%s): %v", tb.nombre, tid, err)
			}
		}
	}
}

func esRLS(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == datos.CodigoSinPrivilegio && strings.Contains(pg.Message, "row-level security")
}

// RLS: el tenant A no ve ni modifica filas del tenant B en ninguna tabla.
func TestRLS_AislamientoEntreTenants(t *testing.T) {
	e := nuevoEntorno(t)
	tA, tB, tC := testkit.TenantA, testkit.TenantB, uuid.Must(uuid.NewV7())
	e.sembrar(t, tA, tB)
	ctx := t.Context()

	// contar devuelve el total visible para tid y cuántas no son suyas.
	contar := func(t *testing.T, tid uuid.UUID, tabla string) (total, ajenas int) {
		t.Helper()
		err := e.enTenant(ctx, tid, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1) FROM "+tabla, tid).Scan(&total, &ajenas)
		})
		if err != nil {
			t.Fatal(err)
		}
		return total, ajenas
	}

	for _, tb := range tablasTenant {
		t.Run(tb.nombre, func(t *testing.T) {
			if total, ajenas := contar(t, tA, tb.nombre); total != 1 || ajenas != 0 {
				t.Fatalf("A ve %d filas (%d ajenas)", total, ajenas)
			}
			// Sin tenant en la sesión: cero filas.
			var n int
			if err := e.app.QueryRow(ctx, "SELECT count(*) FROM "+tb.nombre).Scan(&n); err != nil || n != 0 {
				t.Fatalf("sin tenant ve %d filas, err=%v", n, err)
			}
			// UPDATE y DELETE sobre las de B: 0 filas (o sin privilegio).
			for s, sinPrivilegio := range map[string]bool{
				fmt.Sprintf("UPDATE %s SET %s WHERE tenant_id = $1", tb.nombre, tb.actualizar): tb.sinUpdate,
				fmt.Sprintf("DELETE FROM %s WHERE tenant_id = $1", tb.nombre):                  tb.sinDelete,
			} {
				n, err := e.exec(ctx, tA, s, tB)
				if sinPrivilegio {
					if !datos.EsCodigo(err, datos.CodigoSinPrivilegio) {
						t.Fatalf("%s: se esperaba sin privilegio, fue %v", s, err)
					}
				} else if err != nil || n != 0 {
					t.Fatalf("%s: A modificó %d filas de B, err=%v", s, n, err)
				}
			}
			// INSERT con otro tenant_id: lo rechaza la política (WITH CHECK). Tenant C, sin
			// filas, para que no choque antes con un índice único.
			err := e.enTenant(ctx, tA, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, sql(tC, tb.sembrar))
				return err
			})
			if !esRLS(err) {
				t.Fatalf("INSERT con otro tenant: se esperaba violación de RLS, fue %v", err)
			}
			// La fila de B sigue ahí.
			if total, _ := contar(t, tB, tb.nombre); total != 1 {
				t.Fatalf("B tiene %d filas", total)
			}
		})
	}
}

// Toda tabla de public con tenant_id tiene RLS habilitada y forzada, y está
// en tablasTenant (o es de plataforma): una tabla nueva obliga a probarla. Las
// particiones del kardex, además, no se pueden leer ni escribir directamente.
func TestRLS_TodasLasTablasConTenant(t *testing.T) {
	e := nuevoEntorno(t)
	rows, err := e.app.Query(t.Context(), `
		SELECT c.relname::text, c.relrowsecurity AND c.relforcerowsecurity, c.relispartition,
		       has_table_privilege(c.oid, 'SELECT') OR has_table_privilege(c.oid, 'INSERT')
		       OR has_table_privilege(c.oid, 'UPDATE') OR has_table_privilege(c.oid, 'DELETE')
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
		   AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped)`)
	if err != nil {
		t.Fatal(err)
	}
	pendientes := map[string]bool{"outbox": true, "inbox": true, "idempotencia": true}
	for _, tb := range tablasTenant {
		pendientes[tb.nombre] = true
	}
	var nombre string
	var rls, particion, acceso bool
	particiones := 0
	if _, err := pgx.ForEachRow(rows, []any{&nombre, &rls, &particion, &acceso}, func() error {
		if !rls {
			t.Errorf("%s: sin RLS forzada", nombre)
		}
		if particion {
			particiones++
			if acceso {
				t.Errorf("%s: la app accede a la partición directamente", nombre)
			}
			return nil
		}
		if !pendientes[nombre] {
			t.Errorf("%s: tiene tenant_id y no está en tablasTenant", nombre)
		}
		delete(pendientes, nombre)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if particiones != 5 { // DEFAULT, el mes actual y tres más
		t.Errorf("%d particiones, se esperaban 5", particiones)
	}
	for n := range pendientes {
		t.Errorf("%s no aparece como tabla con tenant_id", n)
	}
}

// INV-R2 en la base: ni el físico, ni el reservado, ni el disponible pueden
// quedar negativos, en existencias ni en lotes, al insertar o al actualizar.
func TestINVR2_ChecksRechazanNegativos(t *testing.T) {
	e := nuevoEntorno(t)
	tA := testkit.TenantA
	e.sembrar(t, tA) // físico 10, reservado 4
	ctx := t.Context()

	for _, tabla := range []string{"existencias", "lotes"} {
		alta := `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, reservado) VALUES ('{T}', gen_random_uuid(), '{EST}', %s, %s)`
		if tabla == "lotes" {
			alta = `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, orden, fisico, reservado)
			        VALUES (gen_random_uuid(), '{T}', gen_random_uuid(), '{EST}', 'X', '2026-12-01', 1, %s, %s)`
		}
		for _, c := range []struct{ nombre, sql, restriccion string }{
			{"alta con físico negativo", fmt.Sprintf(alta, "-0.000001", "0"), "_fisico"},
			{"alta con reservado negativo", fmt.Sprintf(alta, "0", "-0.000001"), "_reservado"},
			{"alta con disponible negativo", fmt.Sprintf(alta, "5", "5.000001"), "_reservado_fisico"},
			{"salida mayor que el físico", "UPDATE " + tabla + " SET fisico = fisico - 11, reservado = 0", "_fisico"},
			{"liberar más de lo reservado", "UPDATE " + tabla + " SET reservado = reservado - 5", "_reservado"},
			{"reservar más que el físico", "UPDATE " + tabla + " SET reservado = reservado + 7", "_reservado_fisico"},
			{"salida que deja el físico bajo lo reservado", "UPDATE " + tabla + " SET fisico = fisico - 7", "_reservado_fisico"},
		} {
			t.Run(tabla+"/"+c.nombre, func(t *testing.T) {
				_, err := e.exec(ctx, tA, c.sql)
				var pg *pgconn.PgError
				if !errors.As(err, &pg) || pg.Code != codCheck || pg.ConstraintName != tabla+c.restriccion {
					t.Fatalf("se esperaba el CHECK %s%s, fue %v", tabla, c.restriccion, err)
				}
			})
		}
	}

	// Los límites sí se aceptan, y disponible se calcula solo.
	var disponible string
	if err := e.enTenant(ctx, tA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "UPDATE existencias SET reservado = fisico RETURNING disponible::text").Scan(&disponible)
	}); err != nil || disponible != "0.000000" {
		t.Fatalf("disponible %q, err=%v", disponible, err)
	}
	if _, err := e.exec(ctx, tA, "UPDATE existencias SET fisico = 0, reservado = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.exec(ctx, tA, "UPDATE existencias SET disponible = 5"); err == nil {
		t.Fatal("disponible se pudo escribir")
	}
}

// Demás restricciones del modelo y FK que no cruzan de empresa.
func TestRestricciones(t *testing.T) {
	e := nuevoEntorno(t)
	tA, tB := testkit.TenantA, testkit.TenantB
	e.sembrar(t, tA, tB)
	ctx := t.Context()

	lote := `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, orden) VALUES (gen_random_uuid(), '{T}', '{PRO}', %s, '2026-12-01', 1)`
	linea := `INSERT INTO reserva_lineas (reserva_id, tenant_id, linea_id, producto_id, establecimiento_id, lote_id, cantidad_base) VALUES (%s, '{T}', '1', '{PRO}', '{EST}', %s)`
	doc := `INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id, establecimiento_destino_id, guia) VALUES (gen_random_uuid(), '{T}', %s)`
	mov := `INSERT INTO movimientos (id, tenant_id, documento_id, lote_id, tipo, producto_id, establecimiento_id, cantidad_base, saldo_base, fecha_negocio, unidad_origen_id)
	        VALUES (gen_random_uuid(), '{T}', %s, 'RETIRO', '{PRO}', '{EST}', %s)`
	for _, c := range []struct{ nombre, sql, codigo string }{
		{"código de lote repetido (mayúsculas)", fmt.Sprintf(lote, `'{EST}', 'l-1'`), datos.CodigoUnico},
		{"liberada sin motivo", `UPDATE reservas SET estado = 'LIBERADA'`, codCheck},
		{"motivo sin liberar", `UPDATE reservas SET motivo_liberacion = 'EXPIRADA'`, codCheck},
		{"número sin referencia", `UPDATE documentos_movimiento SET referencia_numero = 'F001-1'`, codCheck},
		{"dos reservas sin liberar de una venta", `INSERT INTO reservas (id, tenant_id, venta_id, estado, expira_en) VALUES (gen_random_uuid(), '{T}', '{VEN}', 'VIGENTE', now())`, datos.CodigoUnico},
		{"línea sin lote repetida", fmt.Sprintf(linea, `'{RES}'`, `NULL, 1`), datos.CodigoUnico},
		{"línea con cantidad 0", fmt.Sprintf(linea, `'{RES}'`, `'{LOT}', 0`), codCheck},
		{"reserva de otra empresa", fmt.Sprintf(linea, `'`+id(tB, "RES")+`'`, `'{LOT}', 1`), codFK},
		{"lote de otra empresa en una reserva", fmt.Sprintf(linea, `'{RES}'`, `'`+id(tB, "LOT")+`', 1`), codFK},
		{"transferencia sin destino", fmt.Sprintf(doc, `'TRANSFERENCIA', '{EST}', NULL, NULL`), codCheck},
		{"transferencia al mismo establecimiento", fmt.Sprintf(doc, `'TRANSFERENCIA', '{EST}', '{EST}', NULL`), codCheck},
		{"destino en un retiro", fmt.Sprintf(doc, `'RETIRO', '{EST}', '{PRO}', NULL`), codCheck},
		{"guía en un retiro", fmt.Sprintf(doc, `'RETIRO', '{EST}', NULL, '{}'`), codCheck},
		{"guía sin estado", fmt.Sprintf(doc, `'TRANSFERENCIA', '{EST}', '{PRO}', '{}'`), codCheck},
		{"guía con otro estado", fmt.Sprintf(doc, `'TRANSFERENCIA', '{EST}', '{PRO}', '{"estado": "FIRMADO"}'`), codCheck},
		{"movimiento de 0", fmt.Sprintf(mov, `'{DOC}', NULL`, `0, 8, current_date, NULL`), codCheck},
		{"unidad de origen sin cantidad", fmt.Sprintf(mov, `'{DOC}', NULL`, `-1, 8, current_date, '{UNI}'`), codCheck},
		{"documento de otra empresa", fmt.Sprintf(mov, `'`+id(tB, "DOC")+`', NULL`, `-1, 8, current_date, NULL`), codFK},
		{"lote de otra empresa en el kardex", fmt.Sprintf(mov, `'{DOC}', '`+id(tB, "LOT")+`'`, `-1, 8, current_date, NULL`), codFK},
		{"producto contado dos veces", `INSERT INTO conteo_inicial_lineas (tenant_id, establecimiento_id, producto_id, contado_en) VALUES ('{T}', '{EST}', '{PRO}', now())`, datos.CodigoUnico},
		{"lote de otra empresa en un conteo", `INSERT INTO conteo_inicial_lineas (tenant_id, establecimiento_id, producto_id, lote_id, contado_en) VALUES ('{T}', '{EST}', '{PRO}', '` + id(tB, "LOT") + `', now())`, codFK},
		{"evento omitido con productos y sin establecimiento", `UPDATE eventos_omitidos SET productos = ARRAY['{PRO}'::uuid]`, codCheck},
		{"módulo apagado y ACTIVO", `UPDATE estado_tenant SET modulo_on = false, estado = 'ACTIVO'`, codCheck},
		{"dos unidades base", `INSERT INTO r_producto_unidades SELECT tenant_id, gen_random_uuid(), producto_id, 'X', 'X', 'NIU', 2, true, true FROM r_producto_unidades`, datos.CodigoUnico},
	} {
		t.Run(c.nombre, func(t *testing.T) {
			if _, err := e.exec(ctx, tA, c.sql); !datos.EsCodigo(err, c.codigo) {
				t.Fatalf("se esperaba %s, fue %v", c.codigo, err)
			}
		})
	}
	// Lo que sí se permite: el mismo código en otro establecimiento y una línea repartida entre lotes.
	for _, s := range []string{fmt.Sprintf(lote, `'{PRO}', 'L-1'`), fmt.Sprintf(linea, `'{RES}'`, `'{LOT}', 1`)} {
		if _, err := e.exec(ctx, tA, s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := e.app.Exec(ctx, "ALTER TABLE existencias DROP CONSTRAINT existencias_fisico"); !datos.EsCodigo(err, datos.CodigoSinPrivilegio) {
		t.Errorf("app con DDL: %v", err)
	}
}

// El job crea las particiones que faltan; cada movimiento cae en la de su mes
// (UTC) y, sin partición, en la DEFAULT.
func TestParticiones(t *testing.T) {
	e := nuevoEntorno(t)
	tA := testkit.TenantA
	e.sembrar(t, tA)
	ctx := t.Context()
	ahora := time.Now().UTC()

	if n, err := particiones.Asegurar(ctx, e.app, ahora, 3); err != nil || n != 0 {
		t.Fatalf("recién migrada: creó %d, err=%v", n, err)
	}
	if n, err := particiones.Asegurar(ctx, e.app, ahora, 12); err != nil || n != 9 {
		t.Fatalf("12 meses: creó %d (se esperaban 9), err=%v", n, err)
	}
	// Meses pasados, para el histórico migrado (T9); varias instancias a la vez.
	pasado := time.Date(2020, time.November, 15, 0, 0, 0, 0, time.UTC)
	total := make(chan int, 4)
	for range cap(total) {
		go func() {
			n, err := particiones.Asegurar(ctx, e.app, pasado, 2)
			if err != nil {
				t.Error(err)
			}
			total <- n
		}()
	}
	creadas := 0
	for range cap(total) {
		creadas += <-total
	}
	if creadas != 3 {
		t.Fatalf("en paralelo se crearon %d, se esperaban 3", creadas)
	}

	insertar := `INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, cantidad_base, saldo_base, fecha_negocio, registrado_en)
	             VALUES (gen_random_uuid(), '{T}', '{DOC}', 'INICIAL', '{PRO}', '{EST}', 1, 1, '2020-11-30', $1) RETURNING tableoid::regclass::text`
	for instante, tabla := range map[string]string{
		"2020-11-30T23:59:59.999999Z": "movimientos_2020_11",
		"2020-12-01T00:00:00Z":        "movimientos_2020_12",
		"2020-11-30T20:00:00-05:00":   "movimientos_2020_12", // ya es diciembre en UTC
		"2021-02-01T00:00:00Z":        "movimientos_default",
	} {
		var en string
		if err := e.enTenant(ctx, tA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, sql(tA, insertar), instante).Scan(&en)
		}); err != nil || en != tabla {
			t.Errorf("%s cayó en %q, se esperaba %s, err=%v", instante, en, tabla, err)
		}
	}
	// El mes con filas en DEFAULT ya no se puede crear: es un error visible y los demás siguen.
	n, err := particiones.Asegurar(ctx, e.app, time.Date(2021, time.February, 1, 0, 0, 0, 0, time.UTC), 1)
	if n != 1 || !datos.EsCodigo(err, codCheck) {
		t.Errorf("con filas en DEFAULT: creó %d, err=%v", n, err)
	}
	for _, mes := range []string{"1999-01-01", "2999-01-01"} {
		if _, err := e.app.Exec(ctx, "SELECT crear_particion_movimientos($1::text::date)", mes); !datos.EsCodigo(err, "22023") {
			t.Errorf("mes %s: %v", mes, err)
		}
	}
	// Las creadas por el job también aíslan.
	if _, err := e.exec(ctx, tA, "SELECT count(*) FROM movimientos_2020_11"); !datos.EsCodigo(err, datos.CodigoSinPrivilegio) {
		t.Errorf("la app lee la partición directamente: %v", err)
	}
	var ajenas int
	if err := e.enTenant(ctx, testkit.TenantB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM movimientos").Scan(&ajenas)
	}); err != nil || ajenas != 0 {
		t.Errorf("B ve %d movimientos de A, err=%v", ajenas, err)
	}
}

// Las migraciones del servicio bajan hasta 0 y vuelven a subir (desarrollo),
// sin tocar las de plataforma.
func TestMigraciones_Reversibles(t *testing.T) {
	e := nuevoEntorno(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	if _, err := proveedor(t, e.bd.Owner).DownTo(ctx, 0); err != nil {
		t.Fatal(err)
	}
	var propias, plataforma int
	if err := e.app.QueryRow(ctx, `SELECT count(*) FILTER (WHERE tablename NOT IN ('outbox', 'inbox', 'idempotencia')),
		count(*) FILTER (WHERE tablename = 'outbox') FROM pg_tables WHERE schemaname = 'public'`).Scan(&propias, &plataforma); err != nil ||
		propias != 0 || plataforma != 1 {
		t.Fatalf("tras bajar: %d tablas propias, outbox=%d, err=%v", propias, plataforma, err)
	}
	if err := datos.Migrate(ctx, e.bd.Owner, migrations.FS); err != nil {
		t.Fatal(err)
	}
	e.sembrar(t, testkit.TenantA)
	// Los privilegios se restablecen al subir.
	if _, err := e.exec(ctx, testkit.TenantA, "UPDATE movimientos SET saldo_base = 0"); !datos.EsCodigo(err, datos.CodigoSinPrivilegio) {
		t.Fatalf("app modifica el kardex tras re-migrar: %v", err)
	}
}

func proveedor(t *testing.T, dsn string) *goose.Provider {
	t.Helper()
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cc)
	t.Cleanup(func() { _ = db.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS,
		goose.WithTableName(datos.Esquema+".goose_db_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

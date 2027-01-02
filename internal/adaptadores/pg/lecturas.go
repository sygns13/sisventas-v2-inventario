package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Lector implementa aplicacion.Lecturas (subgrafo GraphQL) sobre el pool de
// inventario_app: cada llamada, en su datos.InTenantTx (RLS).
type Lector struct {
	pool *pgxpool.Pool
}

// NuevoLector crea el lector.
func NuevoLector(pool *pgxpool.Pool) *Lector { return &Lector{pool: pool} }

var _ aplicacion.Lecturas = (*Lector)(nil)

func leer[T any](ctx context.Context, pool *pgxpool.Pool, fn func(q *sqlc.Queries) (T, error)) (out T, err error) {
	err = datos.InTenantTx(ctx, pool, func(tx pgx.Tx) (err error) {
		out, err = fn(sqlc.New(tx))
		return err
	})
	return out, err
}

func (l *Lector) AsignacionDe(ctx context.Context, usuario string) (aplicacion.Asignacion, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) (aplicacion.Asignacion, error) { return asignacion(ctx, q, usuario) })
}

// permitidos para el filtro SQL: nil (NULL) = todos. Si no los tiene todos,
// nunca es nil, aunque no tenga ninguno.
func permitidos(a aplicacion.Asignacion) []uuid.UUID {
	if a.Todos {
		return nil
	}
	return append([]uuid.UUID{}, a.Establecimientos...)
}

// pagina lee las filas y, solo si no se deduce de ellas, el total.
func pagina[F, T any](ctx context.Context, l *Lector, t aplicacion.Tramo, convertir func([]F, error) ([]T, error),
	filas func(q *sqlc.Queries) ([]F, error), contar func(q *sqlc.Queries) (int64, error)) (out []T, total int, err error) {
	out, err = leer(ctx, l.pool, func(q *sqlc.Queries) ([]T, error) {
		xs, err := convertir(filas(q))
		if err != nil {
			return nil, err
		}
		if n := len(xs); n < t.Limite && (n > 0 || t.Desde == 0) {
			total = t.Desde + n
			return xs, nil
		}
		n, err := contar(q)
		total = int(n)
		return xs, err
	})
	return out, total, err
}

// entero: límites y desplazamientos ya validados.
func entero(n int) int32 { return int32(n) } //nolint:gosec // G115: Consultas los acota

func (l *Lector) Inventario(ctx context.Context, f aplicacion.FiltroInventario) ([]dominio.Existencia, int, error) {
	p := sqlc.ContarInventarioParams{
		EstablecimientoID: f.EstablecimientoID, Estado: aTexto((*string)(f.Estado)), CategoriaID: aUUID(f.CategoriaID), MarcaID: aUUID(f.MarcaID), Palabras: f.Palabras,
	}
	return pagina(ctx, l, f.Tramo, func(fs []sqlc.InventarioStock, err error) ([]dominio.Existencia, error) {
		return existencias(fs, err, func(x sqlc.InventarioStock) sqlc.ExistenciasPorClaveRow {
			return sqlc.ExistenciasPorClaveRow{
				ProductoID: x.ProductoID, EstablecimientoID: x.EstablecimientoID, Fisico: x.Fisico, Reservado: x.Reservado,
				CostoPromedio: x.CostoPromedio, Version: x.Version, StockMinimo: x.Minimo,
			}
		})
	}, func(q *sqlc.Queries) ([]sqlc.InventarioStock, error) {
		return q.InventarioPagina(ctx, sqlc.InventarioPaginaParams{
			EstablecimientoID: p.EstablecimientoID, Estado: p.Estado, CategoriaID: p.CategoriaID, MarcaID: p.MarcaID, Palabras: p.Palabras,
			Limite: entero(f.Limite), Desde: entero(f.Desde),
		})
	}, func(q *sqlc.Queries) (int64, error) { return q.ContarInventario(ctx, p) })
}

func (l *Lector) ConteosPorEstado(ctx context.Context, establecimiento uuid.UUID) (aplicacion.ConteosEstado, error) {
	f, err := leer(ctx, l.pool, func(q *sqlc.Queries) (sqlc.ConteosPorEstadoRow, error) {
		return q.ConteosPorEstado(ctx, establecimiento)
	})
	return aplicacion.ConteosEstado{Todos: int(f.Todos), Bajo: int(f.Bajo), Agotado: int(f.Agotado)}, err
}

func (l *Lector) Existencias(ctx context.Context, claves []aplicacion.ClaveExistencia) ([]dominio.Existencia, error) {
	return existenciasPorClave(ctx, l.pool, claves, false)
}

func existenciasPorClave(ctx context.Context, pool *pgxpool.Pool, claves []aplicacion.ClaveExistencia, congeladas bool) ([]dominio.Existencia, error) {
	b, err := json.Marshal(claves)
	if err != nil {
		return nil, err
	}
	return leer(ctx, pool, func(q *sqlc.Queries) ([]dominio.Existencia, error) {
		fs, err := q.ExistenciasPorClave(ctx, sqlc.ExistenciasPorClaveParams{Claves: b, Congeladas: congeladas})
		return existencias(fs, err, func(x sqlc.ExistenciasPorClaveRow) sqlc.ExistenciasPorClaveRow { return x })
	})
}

func (l *Lector) ExistenciasDeProductos(ctx context.Context, productos []uuid.UUID, de aplicacion.Asignacion) ([]dominio.Existencia, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]dominio.Existencia, error) {
		fs, err := q.ExistenciasDeProductos(ctx, sqlc.ExistenciasDeProductosParams{Productos: productos, Permitidos: permitidos(de)})
		return existencias(fs, err, func(x sqlc.ExistenciasDeProductosRow) sqlc.ExistenciasPorClaveRow {
			return sqlc.ExistenciasPorClaveRow(x)
		})
	})
}

func existencias[F any](fs []F, err error, fila func(F) sqlc.ExistenciasPorClaveRow) ([]dominio.Existencia, error) {
	if err != nil {
		return nil, err
	}
	out := make([]dominio.Existencia, 0, len(fs))
	for _, x := range fs {
		f := fila(x)
		ns, err := numerics(f.Fisico, f.Reservado)
		if err != nil {
			return nil, err
		}
		e := dominio.Existencia{ProductoID: f.ProductoID, EstablecimientoID: f.EstablecimientoID, Fisico: ns[0], Reservado: ns[1], Version: f.Version}
		if e.CostoPromedio, err = deNumeric(f.CostoPromedio); err != nil {
			return nil, err
		}
		if e.Minimo, err = deNumeric(f.StockMinimo); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func (l *Lector) LotesDeExistencias(ctx context.Context, claves []aplicacion.ClaveExistencia, vigentes bool, hoy dominio.Fecha) ([]dominio.Lote, error) {
	b, err := json.Marshal(claves)
	if err != nil {
		return nil, err
	}
	dia, err := aFecha(hoy)
	if err != nil {
		return nil, err
	}
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]dominio.Lote, error) {
		return aLotes(q.LotesDeExistencias(ctx, sqlc.LotesDeExistenciasParams{Claves: b, Vigentes: vigentes, Hoy: dia}))
	})
}

func fechaOpcional(f *dominio.Fecha) (pgtype.Date, error) {
	if f == nil {
		return pgtype.Date{}, nil
	}
	return aFecha(*f)
}

func (l *Lector) Lotes(ctx context.Context, f aplicacion.FiltroLotes) ([]dominio.Lote, int, error) {
	desde, err1 := fechaOpcional(f.VenceDesde)
	hasta, err2 := fechaOpcional(f.VenceHasta)
	if err := errors.Join(err1, err2); err != nil {
		return nil, 0, err
	}
	p := sqlc.ContarLotesParams{
		EstablecimientoID: aUUID(f.EstablecimientoID), ProductoID: aUUID(f.ProductoID), ConStock: f.ConStock,
		SinVencimiento: f.SinVencimiento, VenceDesde: desde, VenceHasta: hasta, Permitidos: permitidos(f.De),
	}
	if f.Activo != nil {
		p.Activo = pgtype.Bool{Bool: *f.Activo, Valid: true}
	}
	return pagina(ctx, l, f.Tramo, aLotes, func(q *sqlc.Queries) ([]sqlc.Lote, error) {
		return q.LotesPagina(ctx, sqlc.LotesPaginaParams{
			EstablecimientoID: p.EstablecimientoID, ProductoID: p.ProductoID, Activo: p.Activo, ConStock: p.ConStock, SinVencimiento: p.SinVencimiento,
			VenceDesde: desde, VenceHasta: hasta, Permitidos: p.Permitidos, Limite: entero(f.Limite), Desde: entero(f.Desde),
		})
	}, func(q *sqlc.Queries) (int64, error) { return q.ContarLotes(ctx, p) })
}

func (l *Lector) LotesPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Lote, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]dominio.Lote, error) { return aLotes(q.LotesPorIds(ctx, ids)) })
}

func (l *Lector) Movimientos(ctx context.Context, f aplicacion.FiltroMovimientos) ([]aplicacion.MovimientoKardex, int, error) {
	p := sqlc.ContarMovimientosParams{
		RegistradoDesde: f.Rango.Desde, RegistradoHasta: f.Hasta, EstablecimientoID: aUUID(f.EstablecimientoID), ProductoID: aUUID(f.ProductoID), Tipos: f.Tipos,
		Permitidos: permitidos(f.De),
	}
	return pagina(ctx, l, f.Tramo, aKardex, func(q *sqlc.Queries) ([]sqlc.Movimiento, error) {
		return q.MovimientosPagina(ctx, sqlc.MovimientosPaginaParams{
			RegistradoDesde: p.RegistradoDesde, RegistradoHasta: p.RegistradoHasta, EstablecimientoID: p.EstablecimientoID, ProductoID: p.ProductoID, Tipos: p.Tipos,
			Permitidos: p.Permitidos,
			Limite:     entero(f.Limite), Desde: entero(f.Tramo.Desde),
		})
	}, func(q *sqlc.Queries) (int64, error) { return q.ContarMovimientos(ctx, p) })
}

func (l *Lector) MovimientosDeDocumentos(ctx context.Context, documentos []uuid.UUID) ([]aplicacion.MovimientoKardex, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]aplicacion.MovimientoKardex, error) {
		return aKardex(q.MovimientosDeDocumentos(ctx, documentos))
	})
}

func aKardex(fs []sqlc.Movimiento, err error) ([]aplicacion.MovimientoKardex, error) {
	if err != nil {
		return nil, err
	}
	out := make([]aplicacion.MovimientoKardex, 0, len(fs))
	for _, f := range fs {
		ns, err := numerics(f.CantidadBase, f.SaldoBase)
		if err != nil {
			return nil, err
		}
		m := aplicacion.MovimientoKardex{DocumentoID: f.DocumentoID, Movimiento: dominio.Movimiento{
			ID: f.ID, Tipo: dominio.TipoMovimiento(f.Tipo), ProductoID: f.ProductoID, EstablecimientoID: f.EstablecimientoID, LoteID: deUUID(f.LoteID),
			Cantidad: ns[0], Saldo: ns[1], FechaNegocio: *deFecha(f.FechaNegocio), RegistradoEn: f.RegistradoEn.UTC(),
		}}
		if m.Costo, err = deNumeric(f.CostoUnitario); err != nil {
			return nil, err
		}
		if m.PromedioResultante, err = deNumeric(f.CostoPromedioResultante); err != nil {
			return nil, err
		}
		if m.Origen, err = origen(f.UnidadOrigenID, f.CantidadOrigen, f.Factor); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (l *Lector) DocumentosPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Documento, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]dominio.Documento, error) { return aDocumentos(q.DocumentosPorIds(ctx, ids)) })
}

// aDocumentos sin movimientos.
func aDocumentos(fs []sqlc.DocumentosMovimiento, err error) ([]dominio.Documento, error) {
	if err != nil {
		return nil, err
	}
	out := make([]dominio.Documento, 0, len(fs))
	for _, f := range fs {
		d := dominio.Documento{
			ID: f.ID, Tipo: dominio.TipoDocumento(f.Tipo), EstablecimientoID: f.EstablecimientoID, DestinoID: deUUID(f.EstablecimientoDestinoID),
			MotivoCodigo: f.MotivoCodigo.String, EsConteoInicial: f.EsConteoInicial, CreadoPor: f.CreadoPor.String, CreadoEn: f.CreadoEn.UTC(),
		}
		if f.Motivo.Valid {
			d.Motivo = &f.Motivo.String
		}
		if f.ReferenciaTipo.Valid {
			d.Referencia = &dominio.Referencia{
				Tipo: f.ReferenciaTipo.String, ID: f.ReferenciaID.String, Numero: f.ReferenciaNumero.String, RecepcionID: deUUID(f.RecepcionID),
			}
		}
		if f.Guia != nil {
			g, err := deGuia(f.Guia)
			if err != nil {
				return nil, err
			}
			d.Guia = &g
		}
		out = append(out, d)
	}
	return out, nil
}

func (l *Lector) DocumentosDelDia(ctx context.Context, establecimiento uuid.UUID, r aplicacion.Rango, t aplicacion.Tramo) ([]dominio.Documento, int, error) {
	return pagina(ctx, l, t, aDocumentos, func(q *sqlc.Queries) ([]sqlc.DocumentosMovimiento, error) {
		return q.DocumentosDelDia(ctx, sqlc.DocumentosDelDiaParams{
			CreadoDesde: r.Desde, CreadoHasta: r.Hasta, EstablecimientoID: establecimiento, Limite: entero(t.Limite), Desde: entero(t.Desde),
		})
	}, func(q *sqlc.Queries) (int64, error) {
		return q.ContarDocumentosDelDia(ctx, sqlc.ContarDocumentosDelDiaParams{CreadoDesde: r.Desde, CreadoHasta: r.Hasta, EstablecimientoID: establecimiento})
	})
}

func (l *Lector) Transferencias(ctx context.Context, f aplicacion.FiltroTransferencias) ([]dominio.Documento, int, error) {
	p := sqlc.ContarTransferenciasParams{
		CreadoDesde: f.Rango.Desde, CreadoHasta: f.Hasta, EstablecimientoID: aUUID(f.EstablecimientoID), EstadoGuia: aTexto((*string)(f.EstadoGuia)),
		Permitidos: permitidos(f.De),
	}
	return pagina(ctx, l, f.Tramo, aDocumentos, func(q *sqlc.Queries) ([]sqlc.DocumentosMovimiento, error) {
		return q.TransferenciasPagina(ctx, sqlc.TransferenciasPaginaParams{
			CreadoDesde: p.CreadoDesde, CreadoHasta: p.CreadoHasta, EstablecimientoID: p.EstablecimientoID, EstadoGuia: p.EstadoGuia,
			Permitidos: p.Permitidos,
			Limite:     entero(f.Limite), Desde: entero(f.Tramo.Desde),
		})
	}, func(q *sqlc.Queries) (int64, error) { return q.ContarTransferencias(ctx, p) })
}

func (l *Lector) Estado(ctx context.Context) (aplicacion.EstadoInventario, error) {
	return leer(ctx, l.pool, estado(ctx))
}

func estado(ctx context.Context) func(q *sqlc.Queries) (aplicacion.EstadoInventario, error) {
	return func(q *sqlc.Queries) (aplicacion.EstadoInventario, error) {
		e, err := q.EstadoInventario(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return aplicacion.EstadoInventario(e), err
	}
}

func (l *Lector) AvanceConteo(ctx context.Context, maximo int32) ([]aplicacion.AvanceConteo, error) {
	return leer(ctx, l.pool, func(q *sqlc.Queries) ([]aplicacion.AvanceConteo, error) {
		if e, err := estado(ctx)(q); err != nil || e != aplicacion.Inicializando {
			return nil, err
		}
		fs, err := q.AvanceConteoInicial(ctx)
		if err != nil {
			return nil, err
		}
		as, err := q.AvisosPorEstablecimiento(ctx, maximo)
		if err != nil {
			return nil, err
		}
		out := make([]aplicacion.AvanceConteo, 0, len(fs))
		donde := make(map[uuid.UUID]int, len(fs))
		for _, f := range fs {
			donde[f.ID] = len(out)
			a := aplicacion.AvanceConteo{EstablecimientoID: f.ID, Contados: int(f.Contados), PorContar: int(f.PorContar)}
			if f.CerradoEn.Valid {
				a.CerradoEn = new(time.Time)
				*a.CerradoEn = f.CerradoEn.Time.UTC()
			}
			out = append(out, a)
		}
		for _, f := range as {
			i, ok := donde[f.EstablecimientoID]
			if !ok {
				continue
			}
			out[i].Avisos = append(out[i].Avisos, aviso(f.EstablecimientoID, f.ProductoID, f.SinContar))
			out[i].TotalAvisos = int(f.Total)
		}
		return out, nil
	})
}

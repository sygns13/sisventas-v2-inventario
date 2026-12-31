// Servicio inventario (generado desde plataforma/templates/go-service).
//
// Wiring: config → obs → verificador JWT (libs-go/auth, JWKS del IdP) →
// migraciones (rol _owner) → pools _app y _relay → dos conexiones NATS (relay
// y consumidores, R86) → HTTP (REST y subgrafo GraphQL) + gRPC interno + relay
// del outbox + consumidores (réplicas, saga de venta, compras y guías de
// remisión) + jobs (particiones y expiración de reservas), hasta SIGINT/SIGTERM.
//
//	inventario                               sirve
//	inventario salud                         GET /health/ready local (healthcheck del contenedor distroless)
//	inventario replicas -tenant <uuid>...    pide los snapshots de Organización y Catálogo de esas empresas
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"
	"github.com/sygns13/sisventas-v2-libs-go/idem"
	"github.com/sygns13/sisventas-v2-libs-go/obs"

	graphqlapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/graphql"
	grpcapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc"
	httpapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/http"
	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/expiracion"
	"github.com/sygns13/sisventas-v2-inventario/internal/particiones"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
	"github.com/sygns13/sisventas-v2-inventario/migrations"
)

const nombre = "inventario"

// Config del servicio (prefijo SV; 01-plataforma design §9). La del
// verificador JWT se lee aparte con el prefijo SV_IDP (auth.Config).
type Config struct {
	HTTP        httpx.Config
	NATS        eventos.Config
	Particiones particiones.Config
	Reservas    expiracion.Config

	Env      string `env:"ENV" default:"local"`
	DSNApp   string `env:"PG_DSN_APP" required:"true"`   // rol inventario_app (RLS)
	DSNOwner string `env:"PG_DSN_OWNER" required:"true"` // rol inventario_owner (migraciones)
	DSNRelay string `env:"PG_DSN_RELAY" required:"true"` // rol inventario_relay (outbox)

	// GRPCAddr: gRPC interno (design §4.2); solo en sv-internal, sin Traefik ni puerto publicado.
	GRPCAddr string `env:"GRPC_ADDR" default:":9090"`

	// DiasPorVencer: con cuántos días de anticipación un lote está POR_VENCER (design §7).
	DiasPorVencer int `env:"DIAS_POR_VENCER" default:"30"`

	MigrarTimeout time.Duration `env:"MIGRAR_TIMEOUT" default:"2m"`
	ApagadoGracia time.Duration `env:"APAGADO_GRACIA" default:"10s"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "salud" {
		os.Exit(salud())
	}
	if len(os.Args) > 1 && os.Args[1] == "replicas" {
		os.Exit(correrReplicas(os.Args[2:]))
	}
	if err := run(); err != nil {
		slog.Error("terminó con error", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdown, err := obs.Setup(ctx, nombre)
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(sctx)
	}()

	cfg, err := config.Load[Config]("SV")
	if err != nil {
		return err
	}
	if err := errors.Join(cfg.Particiones.Validar(), cfg.Reservas.Validar()); err != nil {
		return err
	}
	// JWT validado en el servicio aunque venga por Traefik (ADR-019, H-IDN-03).
	cfgIdP, err := config.Load[auth.Config]("SV_IDP")
	if err != nil {
		return err
	}
	cfgIdP.Politica = permisos.Politica()
	verificador, err := auth.NewVerifier(ctx, cfgIdP)
	if err != nil {
		return err
	}

	mctx, cancel := context.WithTimeout(ctx, cfg.MigrarTimeout)
	err = datos.Migrate(mctx, cfg.DSNOwner, migrations.FS)
	cancel()
	if err != nil {
		return err
	}

	poolApp, err := datos.Open(ctx, cfg.DSNApp)
	if err != nil {
		return err
	}
	defer poolApp.Close()
	poolRelay, err := datos.Open(ctx, cfg.DSNRelay)
	if err != nil {
		return err
	}
	defer poolRelay.Close()

	// Dos conexiones NATS: el relay no compite con los consumidores (R86, P-PLT-11).
	ncRelay, jsRelay, err := eventos.Connect(nombre+"-relay", cfg.NATS)
	if err != nil {
		return err
	}
	defer func() { _ = ncRelay.Drain() }()
	ncCons, jsCons, err := eventos.Connect(nombre+"-consumidores", cfg.NATS)
	if err != nil {
		return err
	}
	defer func() { _ = ncCons.Drain() }()

	repo := pg.NuevoRepositorio(poolApp)
	svc := aplicacion.NuevoServicio(repo, cfg.Reservas.TTL)
	consultas, err := aplicacion.NuevasConsultas(pg.NuevoLector(poolApp), cfg.DiasPorVencer)
	if err != nil {
		return err
	}

	cfg.HTTP.Checks = []httpx.Check{datos.Check(poolApp), eventos.Check(ncRelay), eventos.Check(ncCons), auth.Check(verificador)}
	srv := httpx.NewServer(cfg.HTTP, httpapi.Rutas(httpapi.Opciones{
		Autenticacion: auth.HTTPMiddleware(verificador),
		Idempotencia:  idem.Middleware(poolApp, idem.Opciones{}),
		Inventario:    svc,
		GraphQL:       graphqlapi.Handler(consultas),
	}))
	srvGRPC := grpcapi.NuevoServidor(verificador, aplicacion.NuevasInternas(repo))
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("gRPC: %w", err)
	}

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		slog.InfoContext(gctx, "escuchando", slog.String("addr", srv.Addr))
		return httpx.Run(gctx, srv, cfg.ApagadoGracia)
	})
	g.Go(func() error {
		slog.InfoContext(gctx, "gRPC escuchando", slog.String("addr", cfg.GRPCAddr))
		return srvGRPC.Serve(lis)
	})
	g.Go(func() error {
		<-gctx.Done()
		apagarGRPC(srvGRPC, cfg.ApagadoGracia)
		return nil
	})
	g.Go(func() error {
		return eventos.RunRelay(gctx, poolRelay, jsRelay, eventos.RelayOpts{EspejoUI: natsapi.EspejoUI})
	})
	g.Go(func() error { return natsapi.ConsumirOrganizacion(gctx, jsCons, poolApp) })
	g.Go(func() error { return natsapi.ConsumirCatalogo(gctx, jsCons, poolApp) })
	g.Go(func() error { return natsapi.ConsumirVentas(gctx, jsCons, poolApp, svc) })
	g.Go(func() error { return natsapi.ConsumirCompras(gctx, jsCons, poolApp, svc) })
	g.Go(func() error { return natsapi.ConsumirFacturacion(gctx, jsCons, poolApp, svc) })
	g.Go(func() error { return particiones.Correr(gctx, poolApp, cfg.Particiones) })
	g.Go(func() error { return expiracion.Correr(gctx, repo, svc, cfg.Reservas) })
	return g.Wait()
}

// apagarGRPC termina las llamadas en curso; pasada la gracia, corta.
func apagarGRPC(s interface {
	GracefulStop()
	Stop()
}, gracia time.Duration) {
	hecho := make(chan struct{})
	go func() { s.GracefulStop(); close(hecho) }()
	select {
	case <-hecho:
	case <-time.After(gracia):
		s.Stop()
	}
}

// salud consulta /health/ready del propio proceso; 0 si responde 200.
func salud() int {
	addr := os.Getenv("SV_HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, puerto, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "SV_HTTP_ADDR inválido:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	//nolint:gosec // G704: URL fija de loopback; solo el puerto sale de SV_HTTP_ADDR.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+net.JoinHostPort("127.0.0.1", puerto)+"/health/ready", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res, err := http.DefaultClient.Do(req) //nolint:gosec // G704: ídem
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "estado", res.StatusCode)
		return 1
	}
	return 0
}

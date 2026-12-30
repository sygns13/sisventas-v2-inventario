package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/obs"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/remotos"
)

type solicitar func(ctx context.Context, tenants []uuid.UUID) (remotos.Encolados, error)

func correrReplicas(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := obs.Setup(ctx, nombre)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(sctx)
	}()
	return replicas(ctx, args, os.Stdout, os.Stderr, solicitarRemotos)
}

// replicas pide los snapshots de las empresas indicadas (H-INV-10). Al menos
// una: "todas" solo lo puede pedir svc-migracion. Las réplicas las llena el
// servicio al consumir los eventos; repetirlo es seguro.
func replicas(ctx context.Context, args []string, out, errOut io.Writer, pedir solicitar) int {
	var tenants []uuid.UUID
	fs := flag.NewFlagSet("inventario replicas", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Func("tenant", "empresa cuyas réplicas se cargan (repetible)", func(s string) error {
		id, err := uuid.Parse(s)
		if err != nil {
			return err
		}
		if id == uuid.Nil {
			return errors.New("uuid nulo")
		}
		tenants = append(tenants, id)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() > 0 || len(tenants) == 0 {
		_, _ = fmt.Fprintln(errOut, "uso: inventario replicas -tenant <uuid> [-tenant <uuid>]...")
		return 1
	}
	enc, err := pedir(ctx, tenants)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "error:", err, "(repetir es seguro)")
		return 1
	}
	_, _ = fmt.Fprintf(out, "snapshots encolados: organizacion=%d catalogo=%d\n", enc.Organizacion, enc.Catalogo)
	return 0
}

// solicitarRemotos lee SV_CATALOGO_GRPC, SV_ORGANIZACION_GRPC y la cuenta de
// servicio (SV_IDP_TOKEN_URL, SV_IDP_CLIENT_ID, SV_IDP_CLIENT_SECRET). El
// servicio no las necesita para arrancar.
func solicitarRemotos(ctx context.Context, tenants []uuid.UUID) (remotos.Encolados, error) {
	cfg, err := config.Load[remotos.Config]("SV")
	if err != nil {
		return remotos.Encolados{}, err
	}
	cfgIdP, err := config.Load[auth.ConfigServicio]("SV_IDP")
	if err != nil {
		return remotos.Encolados{}, err
	}
	f, err := auth.NuevoTokenSource(cfgIdP)
	if err != nil {
		return remotos.Encolados{}, err
	}
	return remotos.SolicitarSnapshots(ctx, cfg, f, tenants)
}

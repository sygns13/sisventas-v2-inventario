package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/remotos"
)

func TestReplicas(t *testing.T) {
	a, b := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for _, c := range []struct {
		nombre  string
		args    []string
		err     error
		codigo  int
		pedidos []uuid.UUID
		mensaje string
	}{
		{"dos empresas", []string{"-tenant", a.String(), "-tenant", b.String()}, nil, 0, []uuid.UUID{a, b}, "organizacion=2 catalogo=5"},
		{"sin empresa", nil, nil, 1, nil, "uso:"},
		{"argumento suelto", []string{"-tenant", a.String(), "x"}, nil, 1, nil, "uso:"},
		{"uuid inválido", []string{"-tenant", "1"}, nil, 1, nil, "invalid"},
		{"uuid nulo", []string{"-tenant", uuid.Nil.String()}, nil, 1, nil, "uuid nulo"},
		{"falla remota", []string{"-tenant", a.String()}, errors.New("catalogo: caído"), 1, []uuid.UUID{a}, "catalogo: caído"},
	} {
		t.Run(c.nombre, func(t *testing.T) {
			var out bytes.Buffer
			var pedidos []uuid.UUID
			codigo := replicas(t.Context(), c.args, &out, &out, func(_ context.Context, ts []uuid.UUID) (remotos.Encolados, error) {
				pedidos = ts
				return remotos.Encolados{Organizacion: 2, Catalogo: 5}, c.err
			})
			if codigo != c.codigo || !slices.Equal(pedidos, c.pedidos) || !strings.Contains(out.String(), c.mensaje) {
				t.Fatalf("código %d, pedidos %v:\n%s", codigo, pedidos, out.String())
			}
		})
	}
}

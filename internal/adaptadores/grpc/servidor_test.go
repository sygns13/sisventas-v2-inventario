package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Un error interno no sale por gRPC; un plazo vencido se distingue, para que el
// cliente pueda reintentar.
func TestEstado(t *testing.T) {
	for want, err := range map[codes.Code]error{
		codes.DeadlineExceeded: fmt.Errorf("consulta: %w", context.DeadlineExceeded),
		codes.Canceled:         fmt.Errorf("consulta: %w", context.Canceled),
		codes.Internal:         errors.New("pq: tabla secreta"),
	} {
		got := status.Convert(estado(t.Context(), err))
		if got.Code() != want {
			t.Errorf("%v: %s, se esperaba %s", err, got.Code(), want)
		}
		if want == codes.Internal && got.Message() != "error interno" {
			t.Errorf("mensaje %q", got.Message())
		}
	}
}

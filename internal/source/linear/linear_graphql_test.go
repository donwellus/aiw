package linear

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGraphQLErrorFormatting(t *testing.T) {
	const complexMessage = "The query is too complex. Complexity: 47565. Maximum allowed complexity: 10000."
	cases := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "com userPresentableMessage",
			body:    `{"errors":[{"message":"Query too complex","extensions":{"userPresentableMessage":"` + complexMessage + `"}}]}`,
			wantErr: "linear: Query too complex (" + complexMessage + ")",
		},
		{
			name:    "sem extensions",
			body:    `{"errors":[{"message":"permissão negada"}]}`,
			wantErr: "linear: permissão negada",
		},
		{
			name:    "mensagem vazia usa userPresentableMessage",
			body:    `{"errors":[{"message":"","extensions":{"userPresentableMessage":"detalhe do provedor"}}]}`,
			wantErr: "linear: detalhe do provedor",
		},
		{
			name:    "não duplica quando igual",
			body:    `{"errors":[{"message":"falha X","extensions":{"userPresentableMessage":"falha X"}}]}`,
			wantErr: "linear: falha X",
		},
		{
			name:    "não duplica quando contido",
			body:    `{"errors":[{"message":"falha X: detalhe","extensions":{"userPresentableMessage":"detalhe"}}]}`,
			wantErr: "linear: falha X: detalhe",
		},
		{
			name:    "múltiplos erros mantêm join",
			body:    `{"errors":[{"message":"primeiro"},{"message":"segundo"}]}`,
			wantErr: "linear: primeiro; segundo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)

			driver := newTestDriverWithConfig(t, server, nil)
			err := driver.graphql(context.Background(), "query Teste { viewer { id } }", nil, nil)
			if err == nil {
				t.Fatal("esperava erro GraphQL")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("erro = %q, esperado %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// Package jsonfile centraliza a serialização JSON gravada em arquivos pelo
// aiw, garantindo exatamente uma quebra de linha final sem alterar o conteúdo
// JSON.
package jsonfile

import "encoding/json"

// EnsureTrailingNewline devolve data acrescido de '\n' quando ainda não
// termina com uma quebra de linha. Não duplica a quebra nem altera o JSON.
func EnsureTrailingNewline(data []byte) []byte {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return append(data, '\n')
	}
	return data
}

// Marshal serializa v como JSON compacto e garante a quebra de linha final.
func Marshal(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return EnsureTrailingNewline(data), nil
}

// MarshalIndent serializa v como JSON indentado e garante a quebra de linha
// final.
func MarshalIndent(v any, prefix, indent string) ([]byte, error) {
	data, err := json.MarshalIndent(v, prefix, indent)
	if err != nil {
		return nil, err
	}
	return EnsureTrailingNewline(data), nil
}

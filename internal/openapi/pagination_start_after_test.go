package openapi

import (
	"fmt"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestParseStartAfterPagination(t *testing.T) {
	t.Parallel()

	const startAfter = `- {name: order, in: query, schema: {type: string}}
        - {name: start_after, in: query, schema: {type: string}}
        - {name: end_before, in: query, schema: {type: string}}`
	const page = `page: {type: object, properties: {nextPage: {type: string}, previousPage: {type: string}}}`
	cursor := spec.Pagination{Type: "cursor", CursorParam: "start_after", LimitParam: "limit", NextCursorPath: "page.nextPage"}
	offset := spec.Pagination{Type: "offset", LimitParam: "limit"}
	for _, tc := range []struct {
		name, params, items, fields string
		want                        spec.Pagination
	}{
		{"nested cursor", startAfter, "widgets", page, cursor},
		{"filters and total", startAfter + `
        - {name: start_at, in: query, schema: {type: string, format: date-time}}`, "widgets", page + `
                  total: {type: integer}`, cursor},
		{"has more only", `- {name: starting_after, in: query, schema: {type: string}}
        - {name: ending_before, in: query, schema: {type: string}}`, "data", "has_more: {type: boolean}",
			spec.Pagination{Type: "cursor", LimitParam: "limit", HasMoreField: "has_more"}},
		{"integer page", startAfter, "widgets", "page: {type: integer}", offset},
		{"no next field", startAfter, "widgets", "page: {type: object, properties: {has_more: {type: boolean}}}", offset},
		{"date filter", "- {name: start_after, in: query, schema: {type: string, format: date-time}}", "widgets", page, offset},
		{"existing offset wins", startAfter + `
        - {name: offset, in: query, schema: {type: integer}}`, "widgets", page,
			spec.Pagination{Type: "offset", CursorParam: "offset", LimitParam: "limit"}},
		{"top-level cursor", startAfter, "widgets", "next_cursor: {type: string}",
			spec.Pagination{Type: "cursor", CursorParam: "start_after", LimitParam: "limit", NextCursorPath: "next_cursor"}},
		{"starting after", "- {name: starting_after, in: query, schema: {type: string}}", "widgets", page,
			spec.Pagination{Type: "cursor", CursorParam: "starting_after", LimitParam: "limit", NextCursorPath: "page.nextPage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse(fmt.Appendf(nil, `openapi: 3.0.3
info: {title: Widgets, version: "1.0"}
servers: [{url: https://widgets.example}]
paths:
  /widgets:
    get:
      operationId: listWidgets
      parameters:
        - {name: limit, in: query, schema: {type: integer}}
        %s
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  %s: {type: array, items: {type: object, properties: {id: {type: string}}}}
                  %s
`, tc.params, tc.items, tc.fields))
			require.NoError(t, err)
			got := parsed.Resources["widgets"].Endpoints["list"].Pagination
			require.Equal(t, &tc.want, got)
		})
	}
}

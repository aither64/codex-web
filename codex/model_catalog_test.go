package codex

import (
	"context"
	"fmt"
	"testing"

	"github.com/coder/websocket"
)

func TestScopedHiddenModelCatalogPreservesSelectionAcrossPages(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprint(scoped), func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for page := 0; page < 2; page++ {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					params := request["params"].(map[string]any)
					if request["method"] != "model/list" || params["includeHidden"] != scoped || params["limit"] != float64(100) {
						return fmt.Errorf("catalog selection changed: %#v", request)
					}
					provider, present := params["modelProvider"]
					if present != scoped || (scoped && provider != "subscription") || (page == 1 && params["cursor"] != "next") {
						return fmt.Errorf("provider/cursor changed: %#v", params)
					}
					var cursor any
					if page == 0 {
						cursor = "next"
					}
					model := "ordinary"
					if page == 1 {
						model = "gpt-daybreak-blue-latest"
					}
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{
						"data": []Model{{ID: "catalog-" + model, Model: model, DefaultReasoningEffort: "low", SupportedReasoningEfforts: []ReasoningEffortOption{{ReasoningEffort: "xhigh"}}}}, "nextCursor": cursor,
					}}); err != nil {
						return err
					}
				}
				return nil
			})
			client := newTestClient(socket)
			defer client.Close()
			var models []Model
			var err error
			if scoped {
				models, err = client.ListModelsWithOptions(context.Background(), ModelListOptions{ModelProvider: "subscription", IncludeHidden: true})
			} else {
				models, err = client.ListModels(context.Background())
			}
			if err != nil || len(models) != 2 {
				t.Fatalf("catalog: %#v, %v", models, err)
			}
			source := ThreadSettings{Model: "old", ReasoningEffort: "xhigh"}
			resolved, err := ResolveForkThreadSettings(models, source, ThreadSettings{Model: "gpt-daybreak-blue-latest"})
			if err != nil || resolved.ReasoningEffort != "xhigh" {
				t.Fatalf("captured effort replaced by target default: %#v, %v", resolved, err)
			}
			for _, target := range []string{"catalog-gpt-daybreak-blue-latest", "daybreak"} {
				if _, err := ResolveForkThreadSettings(models, source, ThreadSettings{Model: target}); err == nil {
					t.Fatal("accepted inexact target", target)
				}
			}
			source.ReasoningEffort = "high"
			if _, err := ResolveForkThreadSettings(models, source, ThreadSettings{Model: "gpt-daybreak-blue-latest"}); err == nil {
				t.Fatal("unsupported inherited effort accepted")
			}
			source.ReasoningEffort = "xhigh"
			models = append(models, models[1])
			if _, err := ResolveForkThreadSettings(models, source, ThreadSettings{Model: "gpt-daybreak-blue-latest"}); err == nil {
				t.Fatal("ambiguous target accepted")
			}
		})
	}
}

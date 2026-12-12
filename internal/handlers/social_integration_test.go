//go:build integration

// The ERP side of "Facebook e Instagram" against a real Odoo with
// andrho_social (the same Odoo as the live sales test):
//
//	LIVE_IT_ODOO=http://127.0.0.1:18069 LIVE_IT_ODOO_DB=lstest \
//	  go test -tags integration -run TestSocialERP ./internal/handlers/
package handlers

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/IngeniosoHacker/andrho-api/internal/insights"
	"github.com/IngeniosoHacker/andrho-api/internal/odoo"
)

func TestSocialERP(t *testing.T) {
	odooURL, odooDB := os.Getenv("LIVE_IT_ODOO"), os.Getenv("LIVE_IT_ODOO_DB")
	if odooURL == "" {
		t.Skip("LIVE_IT_ODOO not set")
	}
	ctx := context.Background()
	cl := odoo.New(odooURL, odooDB, "admin", "admin")
	if _, err := cl.InstallModules(ctx, []string{socialModule}); err != nil {
		t.Fatal(err)
	}
	cl = odoo.New(odooURL, odooDB, "admin", "admin")
	if !cl.HasModel(ctx, socialPostModel) || !cl.HasField(ctx, "product.product", "andrho_catalog_synced_at") {
		t.Fatal("andrho_social not installed")
	}
	// A product with lots of stock that doesn't sell, and a pricey one-off.
	mk := func(name string, price float64, qty float64) int {
		var id int
		if err := cl.Exec(ctx, "product.product", "create", []any{map[string]any{"name": name, "is_storable": true, "list_price": price,
			"standard_price": price / 2, "description_sale": "Hecho a mano", "image_1920": tinyPNG}}, nil, &id); err != nil {
			t.Fatal(err)
		}
		var loc []map[string]any
		_ = cl.SearchRead(ctx, "stock.warehouse", nil, []string{"lot_stock_id"}, "", 1, &loc)
		var qid int
		if err := cl.Exec(ctx, "stock.quant", "create", []any{map[string]any{"product_id": id,
			"location_id": int(loc[0]["lot_stock_id"].([]any)[0].(float64)), "inventory_quantity": qty}}, nil, &qid); err != nil {
			t.Fatal(err)
		}
		if err := cl.Exec(ctx, "stock.quant", "action_apply_inventory", []any{[]int{qid}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	stamp := time.Now().Format("150405")
	bolsa := mk("Bolsa tejida "+stamp, 120, 40)
	chaqueta := mk("Chaqueta de cuero "+stamp, 450, 2)

	// The rules read the real ERP.
	res := insights.Run(ctx, insights.Sources{Odoo: cl, HasPage: true}, nil, "acc", "facebook")
	types := map[string][]int{}
	for _, p := range res.Proposals {
		if p.Action != nil {
			types[p.Action.Type] = p.Action.ProductIDs
		}
	}
	if !contains(types["meta_post"], bolsa) || !contains(types["meta_catalog_sync"], bolsa) || !contains(types["marketplace_draft"], chaqueta) {
		t.Fatalf("proposals %+v", types)
	}

	// What AndRho does on accepting, recorded in the ERP.
	products, err := erpProducts(ctx, cl, []int{chaqueta, bolsa})
	if err != nil || len(products) != 2 || products[0].ID != chaqueta || products[1].Qty != 40 {
		t.Fatalf("products %+v %v", products, err)
	}
	imgs, err := productImages(ctx, cl, []int{bolsa})
	if err != nil || len(imgs[bolsa]) == 0 {
		t.Fatal("image", err)
	}
	postID := socialLog(ctx, cl, map[string]any{"channel": "instagram", "kind": "scheduled", "state": "scheduled",
		"caption": "✨ Bolsa", "product_ids": []int{bolsa}, "scheduled_at": odooTime(time.Now().Add(time.Hour)), "suggestion_ref": "s1"})
	if postID == 0 {
		t.Fatal("andrho_log")
	}
	socialSetResult(ctx, cl, postID, map[string]any{"state": "published", "external_id": "IGM1", "published_at": odooTime(time.Now())})
	var drafts []int
	if err := cl.Exec(ctx, socialPostModel, "andrho_marketplace_drafts", []any{[]int{chaqueta}, "s2"}, nil, &drafts); err != nil || len(drafts) != 1 {
		t.Fatal("drafts", drafts, err)
	}
	if err := cl.Exec(ctx, socialPostModel, "action_mark_published", []any{drafts}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := cl.Exec(ctx, "product.product", "andrho_mark_catalog_synced", []any{[]int{bolsa}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	_ = cl.SearchRead(ctx, socialPostModel, []any{[]any{"id", "in", []int{postID, drafts[0]}}}, []string{"state", "external_id", "title", "price"}, "id", 2, &rows)
	if len(rows) != 2 || rows[0]["state"] != "published" || rows[0]["external_id"] != "IGM1" || rows[1]["state"] != "published" || rows[1]["price"].(float64) != 450 {
		t.Fatalf("records %v", rows)
	}
	// Once posted and in the catalog the bolsa isn't suggested again; the
	// chaqueta, listed on Marketplace, still may go to the catalog.
	res = insights.Run(ctx, insights.Sources{Odoo: cl, HasPage: true}, nil, "acc", "facebook")
	for _, p := range res.Proposals {
		if p.Action == nil {
			continue
		}
		if contains(p.Action.ProductIDs, bolsa) || (p.Action.Type != "meta_catalog_sync" && contains(p.Action.ProductIDs, chaqueta)) {
			t.Fatalf("suggested again: %+v", p.Action)
		}
	}
}

func contains(ids []int, id int) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

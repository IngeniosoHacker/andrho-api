package meta

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPagePostScheduledGallery(t *testing.T) {
	var mu sync.Mutex
	uploads, feed := 0, map[string]any{}
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v27.0/PAGE/photos":
			_ = r.ParseMultipartForm(1 << 20)
			if r.FormValue("published") != "false" || r.FormValue("temporary") != "true" {
				t.Errorf("upload form %v", r.MultipartForm.Value)
			}
			uploads++
			w.Write([]byte(`{"id":"PH` + string(rune('0'+uploads)) + `"}`))
		case "/v27.0/PAGE/feed":
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &feed)
			w.Write([]byte(`{"id":"PAGE_99"}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	at := time.Now().Add(2 * time.Hour)
	id, err := c.PagePost(context.Background(), "PAGE", "tok", "Hola", []Photo{{Data: []byte("a"), Filename: "a.png"}, {Data: []byte("b"), Filename: "b.png"}}, at)
	if err != nil || id != "PAGE_99" {
		t.Fatal(id, err)
	}
	if uploads != 2 || feed["published"] != false || feed["unpublished_content_type"] != "SCHEDULED" ||
		int64(feed["scheduled_publish_time"].(float64)) != at.Unix() || len(feed["attached_media"].([]any)) != 2 {
		t.Fatalf("feed %v (uploads %d)", feed, uploads)
	}
	if _, err := c.PagePost(context.Background(), "PAGE", "tok", "x", nil, time.Now().Add(time.Minute)); !errors.Is(err, ErrScheduleWindow) {
		t.Fatalf("window: %v", err)
	}
}

func TestIGPublishCarousel(t *testing.T) {
	IGPollEvery = time.Millisecond
	var calls []string
	polls := map[string]int{}
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == http.MethodGet {
			// Each container is IN_PROGRESS once, then FINISHED.
			id := strings.TrimPrefix(r.URL.Path, "/v27.0/")
			polls[id]++
			if polls[id] == 1 {
				w.Write([]byte(`{"status_code":"IN_PROGRESS"}`))
			} else {
				w.Write([]byte(`{"status_code":"FINISHED"}`))
			}
			return
		}
		if r.URL.Path == "/v27.0/IG/media_publish" {
			for _, id := range []string{"C1", "C2", "CAR"} {
				if polls[id] < 2 {
					t.Errorf("published before %s was FINISHED", id)
				}
			}
		}
		calls = append(calls, r.URL.Path+"?"+q.Get("media_type")+q.Get("is_carousel_item")+q.Get("children")+q.Get("creation_id"))
		switch r.URL.Path {
		case "/v27.0/IG/media":
			if q.Get("media_type") == "CAROUSEL" {
				if q.Get("caption") != "Nuevo" {
					t.Errorf("caption %q", q.Get("caption"))
				}
				w.Write([]byte(`{"id":"CAR"}`))
				return
			}
			w.Write([]byte(`{"id":"C` + string(rune('0'+len(calls))) + `"}`))
		case "/v27.0/IG/media_publish":
			w.Write([]byte(`{"id":"MEDIA1"}`))
		}
	})
	id, err := c.IGPublish(context.Background(), "IG", "tok", "Nuevo", []string{"https://x/1.png", "https://x/2.png"})
	if err != nil || id != "MEDIA1" {
		t.Fatal(id, err)
	}
	want := []string{"/v27.0/IG/media?true", "/v27.0/IG/media?true", "/v27.0/IG/media?CAROUSELC1,C2", "/v27.0/IG/media_publish?CAR"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v", calls)
	}
}

// Meta couldn't process the image: no media_publish, a clear error.
func TestIGPublishContainerError(t *testing.T) {
	IGPollEvery = time.Millisecond
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			w.Write([]byte(`{"status_code":"ERROR","status":"image download failed"}`))
		case r.URL.Path == "/v27.0/IG/media":
			w.Write([]byte(`{"id":"C1"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	if _, err := c.IGPublish(context.Background(), "IG", "tok", "Hola", []string{"https://x/1.png"}); err == nil || !strings.Contains(err.Error(), "ERROR") {
		t.Fatalf("want a container error, got %v", err)
	}
}

func TestRecentPostsFormats(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[
		 {"id":"1","created_time":"2026-12-03T01:00:00+0000","attachments":{"data":[{"type":"album"}]},"reactions":{"summary":{"total_count":10}},"comments":{"summary":{"total_count":4}},"shares":{"count":1}},
		 {"id":"2","created_time":"2026-12-04T01:00:00+0000","attachments":{"data":[{"media_type":"photo","type":"photo"}]},"reactions":{"summary":{"total_count":3}},"comments":{"summary":{"total_count":0}}},
		 {"id":"3","created_time":"2026-12-05T01:00:00+0000"}]}`))
	})
	posts, err := c.RecentPosts(context.Background(), "PAGE", "tok", 10)
	if err != nil || len(posts) != 3 {
		t.Fatal(posts, err)
	}
	if posts[0].Format != "carrusel" || posts[0].Engagement() != 15 || posts[1].Format != "foto" || posts[2].Format != "texto" || posts[0].Created.IsZero() {
		t.Fatalf("%+v", posts)
	}
}

func TestSyncCatalogPayload(t *testing.T) {
	var got map[string]any
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v27.0/CAT/items_batch" {
			t.Errorf("path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Write([]byte(`{"handles":["H1"]}`))
	})
	h, err := c.SyncCatalog(context.Background(), "CAT", "utok", []CatalogItem{{RetailerID: "odoo-7", Title: "Blusa", Price: 85, InStock: true, Link: "https://x", ImageLink: "https://x/i.png"}})
	if err != nil || len(h) != 1 {
		t.Fatal(h, err)
	}
	req := got["requests"].([]any)[0].(map[string]any)
	data := req["data"].(map[string]any)
	if req["method"] != "UPDATE" || data["price"] != "85.00 GTQ" || data["availability"] != "in stock" || data["id"] != "odoo-7" {
		t.Fatalf("%v", got)
	}
}

package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type segment struct {
	Key   string    `json:"key"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

var cameraUID = os.Getenv("CAMERA_UID")
var safeKey *regexp.Regexp

func recordings(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		from, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("from"))
		to, endErr := time.Parse(time.RFC3339Nano, r.URL.Query().Get("to"))
		if err != nil || endErr != nil || !from.Before(to) || to.Sub(from) > 24*time.Hour {
			http.Error(w, "invalid time range", 400)
			return
		}
		rows, err := db.QueryContext(r.Context(), `SELECT storage_key,start_at,end_at,size_bytes FROM recording_segments WHERE camera_uid=$3 AND end_at>$1 AND start_at<$2 ORDER BY start_at,storage_key`, from, to, cameraUID)
		if err != nil {
			http.Error(w, "index unavailable", 503)
			return
		}
		defer rows.Close()
		segments := []segment{}
		for rows.Next() {
			var s segment
			var size int64
			if err = rows.Scan(&s.Key, &s.Start, &s.End, &size); err != nil || !safeKey.MatchString(s.Key) {
				http.Error(w, "invalid index", 500)
				return
			}
			if selected := r.URL.Query().Get("session"); selected != "" && selected != s.session() {
				continue
			}
			if available(s, size) {
				segments = append(segments, s)
			}
		}
		if rows.Err() != nil {
			http.Error(w, "incomplete index", 503)
			return
		}
		segments = coverage(segments)
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/api/recordings" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(segments)
			return
		}
		if len(segments) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		target := 1
		for _, s := range segments {
			target = max(target, int(math.Ceil(s.End.Sub(s.Start).Seconds())))
		}
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n", target)
		for i, s := range segments {
			if i > 0 && (s.session() != segments[i-1].session() || s.Start.Sub(segments[i-1].End).Abs() > 10*time.Millisecond) {
				fmt.Fprintln(w, "#EXT-X-DISCONTINUITY")
			}
			fmt.Fprintf(w, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:%.6f,\n/media/%s\n", s.Start.UTC().Format(time.RFC3339Nano), s.End.Sub(s.Start).Seconds(), s.Key)
		}
		fmt.Fprintln(w, "#EXT-X-ENDLIST")
	}
}

func main() {
	if cameraUID == "" {
		cameraUID = "cage"
	}
	if !regexp.MustCompile("^[a-zA-Z0-9-]+$").MatchString(cameraUID) {
		log.Fatal("invalid CAMERA_UID")
	}
	safeKey = regexp.MustCompile("^" + regexp.QuoteMeta(cameraUID) + "/session-(b-)?[0-9]+/[0-9]+[.]ts$")
	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("invalid database configuration")
	}
	defer db.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/recordings", recordings(db))
	mux.HandleFunc("GET /api/play.m3u8", recordings(db))
	mux.HandleFunc("GET /media/{key...}", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		if !safeKey.MatchString(key) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		http.ServeFile(w, r, mediaPath(key))
	})
	endpoint := os.Getenv("RELAY_URL")
	if endpoint == "" {
		endpoint = "http://relay:8889"
	}
	relay, err := url.Parse(endpoint)
	if err != nil || relay.Host == "" || relay.Scheme != "http" {
		log.Fatal("invalid RELAY_URL")
	}
	proxy := httputil.NewSingleHostReverseProxy(relay)
	proxy.ModifyResponse = func(res *http.Response) error {
		res.Header.Del("Access-Control-Allow-Origin")
		if location, err := res.Location(); err == nil {
			res.Header.Set("Location", location.Path)
		}
		return nil
	}
	mux.Handle("POST /cage/whep", proxy)
	mux.Handle("DELETE /cage/whep/{session}", proxy)
	mux.Handle("GET /", http.FileServer(http.Dir("/web")))
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Host != "127.0.0.1:18080" && r.Host != "localhost:18080") || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "local only", 403)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		mux.ServeHTTP(w, r)
	})
	server := http.Server{Addr: ":8080", Handler: local, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second}
	log.Fatal(server.ListenAndServe())
}

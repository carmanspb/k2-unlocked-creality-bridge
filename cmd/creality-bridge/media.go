package main

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

func (m *moonraker) serveMedia(timelapseRoot string) http.Handler {
	client := *m.client
	client.Timeout = 2 * time.Minute
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		root, name := mediaFile(r.URL.Path, timelapseRoot)
		if root == "gcodes" && strings.HasPrefix(name, "/mnt/UDISK/creality/local_gcode/original/") {
			gcode := strings.TrimPrefix(name, "/mnt/UDISK/creality/local_gcode/original/")
			if relativeFile(gcode) && strings.HasSuffix(gcode, ".png") {
				name = m.thumbnailPath(r.Context(), strings.TrimSuffix(gcode, ".png")+".gcode")
			}
		}
		if !relativeFile(name) || root == "" {
			http.NotFound(w, r)
			return
		}
		endpoint, err := m.mediaURL(root, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint, nil)
		if err != nil {
			http.Error(w, "Media unavailable", http.StatusBadGateway)
			return
		}
		if value := r.Header.Get("Range"); value != "" {
			req.Header.Set("Range", value)
		}
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "Media unavailable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		case http.StatusNotFound:
			http.NotFound(w, r)
			return
		default:
			http.Error(w, "Media unavailable", http.StatusBadGateway)
			return
		}
		for _, key := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
			if value := resp.Header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
		if strings.EqualFold(path.Ext(name), ".mp4") &&
			(resp.StatusCode == http.StatusOK ||
				resp.StatusCode == http.StatusPartialContent && resp.Header.Get("Content-Range") != "") {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": path.Base(name)}))
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(resp.StatusCode)
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, resp.Body)
		}
	})
}

func (m *moonraker) mediaURL(root, name string) (string, error) {
	return url.JoinPath(m.baseURL, "server/files", root, (&url.URL{Path: name}).EscapedPath())
}

func mediaFile(requestPath, timelapseRoot string) (root, name string) {
	name = strings.TrimPrefix(requestPath, "/")
	switch {
	case strings.HasPrefix(name, "downloads/video/"):
		root, name = timelapseRoot, strings.TrimPrefix(name, "downloads/video/")
	case timelapseRoot != "" && strings.HasPrefix(name, timelapseRoot+"/"):
		root, name = timelapseRoot, strings.TrimPrefix(name, timelapseRoot+"/")
	case strings.HasPrefix(name, "gcodes/"):
		root, name = "gcodes", strings.TrimPrefix(name, "gcodes/")
	default:
		for _, prefix := range []string{"downloads/thumbnail/", "downloads/humbnail/"} {
			if value, ok := strings.CutPrefix(name, prefix); ok {
				value = strings.TrimPrefix(value, "humbnail/")
				if strings.HasPrefix(value, "/mnt/UDISK/creality/local_gcode/original/") {
					return "gcodes", value
				}
				if ext := strings.ToLower(path.Ext(value)); ext == ".png" || ext == ".jpg" || ext == ".jpeg" {
					return "gcodes", value
				}
				return "", ""
			}
		}
		if strings.EqualFold(path.Ext(name), ".mp4") {
			root = timelapseRoot
		} else if path.Base(name) == name && strings.EqualFold(path.Ext(name), ".png") {
			return "gcodes", "/mnt/UDISK/creality/local_gcode/original/" + name
		}
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4":
		if root == timelapseRoot {
			return root, name
		}
	case ".png", ".jpg", ".jpeg":
		return root, name
	case ".gcode", ".gco", ".g":
		if root == "gcodes" {
			return root, name
		}
	}
	return "", ""
}

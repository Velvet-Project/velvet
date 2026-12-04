package httpapi

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// ClientPluginStore serves enabled official client plugins; the extension registry implements it.
type ClientPluginStore interface {
	ClientPlugins(context.Context) ([]extensions.ClientPlugin, error)
	ClientPluginFile(context.Context, string, string) ([]byte, clientbundle.File, error)
}

type clientPluginFileResponse struct {
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
}

type clientPluginResponse struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	Version    string                     `json:"version"`
	Digest     string                     `json:"digest"`
	Contract   string                     `json:"contract"`
	Slug       string                     `json:"slug"`
	APIVersion string                     `json:"apiVersion"`
	Entry      string                     `json:"entry"`
	Files      []clientPluginFileResponse `json:"files"`
}

var clientPluginHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (handler *Handler) listClientPlugins(response http.ResponseWriter, request *http.Request) {
	items := []clientPluginResponse{}
	if store, ok := handler.extensions.(ClientPluginStore); ok {
		plugins, err := store.ClientPlugins(request.Context())
		if err != nil {
			writeExtensionError(response, request, err)
			return
		}
		for _, plugin := range plugins {
			files := make([]clientPluginFileResponse, 0, len(plugin.Manifest.Files))
			for _, file := range plugin.Manifest.Files {
				files = append(files, clientPluginFileResponse{Path: file.Path, SHA256: file.SHA256,
					ContentType: file.ContentType, Size: file.Size})
			}
			items = append(items, clientPluginResponse{ID: plugin.ID, Name: plugin.Name, Version: plugin.Version,
				Digest: plugin.Digest, Contract: plugin.Manifest.Contract, Slug: plugin.Manifest.Slug,
				APIVersion: plugin.Manifest.APIVersion, Entry: plugin.Manifest.Entry, Files: files})
		}
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, struct {
		Items []clientPluginResponse `json:"items"`
	}{items})
}

func (handler *Handler) serveClientPluginFile(response http.ResponseWriter, request *http.Request) {
	store, ok := handler.extensions.(ClientPluginStore)
	sum := request.PathValue("sha256")
	var body []byte
	var file clientbundle.File
	err := extensions.ErrNotFound
	if ok && clientPluginHashPattern.MatchString(sum) {
		body, file, err = store.ClientPluginFile(request.Context(), request.PathValue("extensionId"), sum)
	}
	if errors.Is(err, extensions.ErrNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "client_plugin_file_not_found", "The file was not found.")
		return
	}
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	etag := strconv.Quote(file.SHA256)
	header := response.Header()
	header.Set("ETag", etag)
	header.Set("Cache-Control", "private, max-age=31536000, immutable")
	if etagMatches(request.Header.Get("If-None-Match"), etag) {
		response.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", file.ContentType)
	header.Set("Content-Length", strconv.Itoa(len(body)))
	response.WriteHeader(http.StatusOK)
	_, _ = response.Write(body)
}

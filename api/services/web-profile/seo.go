package main

import (
	_ "embed"
	"net/http"
)

// Files for search engines and AI assistants. Card pages (/c/<slug>) are not
// listed in the sitemap: they belong to the people who made them.

//go:embed robots.txt
var robotsTXT string

//go:embed llms.txt
var llmsTXT string

//go:embed sitemap.xml
var sitemapXML string

//go:embed og.png
var ogPNG string

//go:embed logo.png
var logoPNG string

// IndexNow key (https://www.indexnow.org): lets this site notify Bing,
// Yandex and the other IndexNow engines when a page changes.
const indexNowKey = "eff054e7c47993730bdf92fe3555b855"

func registerSEO(mux *http.ServeMux) {
	mux.HandleFunc("GET /robots.txt", static("text/plain; charset=utf-8", robotsTXT))
	mux.HandleFunc("GET /llms.txt", static("text/plain; charset=utf-8", llmsTXT))
	mux.HandleFunc("GET /sitemap.xml", static("application/xml; charset=utf-8", sitemapXML))
	mux.HandleFunc("GET /og.png", static("image/png", ogPNG))
	mux.HandleFunc("GET /logo.png", static("image/png", logoPNG))
	mux.HandleFunc("GET /apple-touch-icon.png", static("image/png", logoPNG))
	mux.HandleFunc("GET /"+indexNowKey+".txt", static("text/plain; charset=utf-8", indexNowKey))
}

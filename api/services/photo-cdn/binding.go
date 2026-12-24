package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/dynolabs-io/api/shared/files"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// openStore returns the store and where it is. ours means that we make its
// bucket; with a binding the platform has made it, and our login may not.
func openStore() (s minioStore, endpoint string, ours bool, err error) {
	if dir := os.Getenv("STORE_BINDING_DIR"); dir != "" {
		s, endpoint, err = boundStore(dir)
		return s, endpoint, false, err
	}
	if files.Strict() {
		return s, "", false, errors.New("STORE_BINDING_DIR is not set, and the files of the store are needed from there")
	}
	address := getenv("S3_ENDPOINT", "http://minio.dynolabs.svc:9000")
	endpoint = strings.TrimPrefix(strings.TrimPrefix(address, "http://"), "https://")
	s.bucket = getenv("S3_BUCKET", "vcard-photos")
	s.mc, err = minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(getenv("S3_ACCESS_KEY", "dynolabs-admin"), getenv("S3_SECRET_KEY", ""), ""),
		Secure: strings.HasPrefix(address, "https://"),
	})
	return s, endpoint, true, err
}

// boundStore opens the store of an object-storage binding. An error names the
// file and not what it holds. The files are read once: a change needs a restart.
func boundStore(dir string) (s minioStore, endpoint string, err error) {
	v := map[string]string{}
	for _, name := range []string{"endpoint", "bucket", "region", "access-key-id", "secret-access-key", "path-style"} {
		if v[name], err = files.Read(dir, name); err != nil {
			return s, "", err
		}
	}
	wrong := func(name, why string) error { return fmt.Errorf("file %s %s", filepath.Join(dir, name), why) }

	u, err := url.Parse(v["endpoint"])
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return s, "", wrong("endpoint", "is not an address of the form https://host:port")
	}
	lookup, ok := map[string]minio.BucketLookupType{"true": minio.BucketLookupPath, "false": minio.BucketLookupDNS}[v["path-style"]]
	if !ok {
		return s, "", wrong("path-style", "is neither true nor false")
	}
	transport, err := minio.DefaultTransport(u.Scheme == "https")
	if err != nil {
		return s, "", err
	}
	// The authority may be an empty file: then the public ones count.
	ca, err := files.Read(dir, "ca.crt")
	if err != nil && !errors.Is(err, files.ErrMissing) {
		return s, "", err
	}
	if strings.TrimSpace(ca) != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return s, "", wrong("ca.crt", "holds no certificate")
		}
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}
	s.bucket = v["bucket"]
	s.mc, err = minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(v["access-key-id"], v["secret-access-key"], ""),
		Secure:       u.Scheme == "https",
		Region:       v["region"],
		BucketLookup: lookup,
		Transport:    transport,
	})
	if err != nil {
		return s, "", wrong("endpoint", "is not accepted by the S3 client")
	}
	return s, u.Host, nil
}

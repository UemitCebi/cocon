// Package s3test starts MinIO for tests of S3 code.
package s3test

import (
	"context"
	"net/http"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"cocon.xebi.io/internal/s3"
)

// Image is the MinIO release the tests run against.
const Image = "minio/minio:RELEASE.2023-11-20T22-40-07Z"

// Start runs MinIO until the test ends, creates the buckets and returns the
// account's config (path-style endpoint on 127.0.0.1).
func Start(t *testing.T, buckets ...string) s3.Config {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        Image,
			Cmd:          []string{"server", "/data"},
			Env:          map[string]string{"MINIO_ROOT_USER": "cocon-test", "MINIO_ROOT_PASSWORD": "cocon-test-secret"},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/minio/health/live").WithPort("9000/tcp"),
		}})
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := ctr.PortEndpoint(ctx, "9000/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	cfg := s3.Config{AccessKeyID: "cocon-test", SecretAccessKey: "cocon-test-secret", Region: "us-east-1", Endpoint: ep}
	c, err := s3.New(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range buckets {
		if err := c.CreateBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

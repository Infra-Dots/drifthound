package cli

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"drifthound/internal/server"
)

func newServeCommand() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the scan HTTP API (POST /v1/scans, GET /v1/scans/{id})",
		RunE: func(cmd *cobra.Command, _ []string) error {
			token := os.Getenv("DRIFTHOUND_API_TOKEN")
			if token == "" {
				return fmt.Errorf("DRIFTHOUND_API_TOKEN must be set")
			}
			srv := server.New(token)
			srv.Logf = log.Printf
			log.Printf("drifthound %s listening on %s", version, listen)
			hs := &http.Server{
				Addr:              listen,
				Handler:           srv.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
			}
			return hs.ListenAndServe()
		},
	}
	cmd.Flags().StringVar(&listen, "listen", ":8080", "address to listen on")
	return cmd
}

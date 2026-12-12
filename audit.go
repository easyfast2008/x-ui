package main

import (
	"flag"
	"fmt"
	"os"
	"time"
	"x-ui/config"
	"x-ui/internal/xuifeatures"
)

func queryAudit(args []string) error {
	command := flag.NewFlagSet("audit", flag.ContinueOnError)
	from := command.String("from", "", "start time (RFC3339, required)")
	until := command.String("until", "", "exclusive end time (RFC3339, defaults to now)")
	client := command.String("client", "", "client reference or email")
	destination := command.String("destination", "", "destination IP or hostname")
	port := command.Int("port", 0, "destination port")
	localPort := command.Int("local-port", 0, "observed local socket port")
	if err := command.Parse(args); err != nil {
		return err
	}
	date, err := time.Parse(time.RFC3339, *from)
	if err != nil {
		return fmt.Errorf("provide -from as an RFC3339 timestamp")
	}
	end := time.Now().UTC()
	if *until != "" {
		end, err = time.Parse(time.RFC3339, *until)
		if err != nil {
			return fmt.Errorf("provide -until as an RFC3339 timestamp")
		}
	}
	if !end.After(date) || *port < 0 || *port > 65535 || *localPort < 0 || *localPort > 65535 || command.NArg() != 0 {
		return fmt.Errorf("invalid audit time range or port")
	}
	return xuifeatures.Query(config.GetAuditDir(), xuifeatures.Filter{
		From: date, Until: end, Client: *client, Destination: *destination,
		DestinationPort: *port, LocalPort: *localPort,
	}, os.Stdout)
}

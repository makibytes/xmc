package main

import (
	"os"

	"github.com/makibytes/xmc/broker"
	"github.com/makibytes/xmc/log"
)

func main() {
	rootCmd := broker.GetRootCommand()
	if rootCmd == nil {
		log.Error("No broker loaded - build with a broker tag: artemis, aws, azure, google, ibmmq, kafka, mqtt, nats, pulsar, rabbitmq, redis")
		os.Exit(1)
	}

	if err := rootCmd.Execute(); err != nil {
		log.Error("Error: %s", err)
		os.Exit(1)
	}
}

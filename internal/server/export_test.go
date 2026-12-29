package server

func SendNotice(path, message string) { notifyTo(path, message) }

func DrainOf(config *Config) int { return int(drain(config).Seconds()) }

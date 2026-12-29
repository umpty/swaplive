package hook

func ConnectionIn(output string, fields []string) bool { return hasConnection(output, fields) }
func AliveWithout() bool                               { return connectionAlive(func(string) string { return "" }) }

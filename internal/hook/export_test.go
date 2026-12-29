package hook

func ConnectionIn(output string, fields []string) bool { return hasConnection(output, fields) }

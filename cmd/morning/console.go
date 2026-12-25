package main

func shouldSkipConsoleAttach(args []string, supervised string) bool {
	if len(args) == 0 || supervised == "1" {
		return true
	}
	if args[0] == "__service" {
		return true
	}
	if len(args) >= 2 && args[0] == "agent-session" && args[1] == "__daemon" {
		return true
	}
	return false
}

func shouldAttachConsole(fromCom bool, inType, outType, errType uint32) bool {
	if fromCom {
		return true
	}
	return inType == 0 || outType == 0 || errType == 0
}

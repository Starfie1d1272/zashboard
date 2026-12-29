package main

import "context"

func (a *application) recorderServiceCommand(_ context.Context, args []string) result {
	return failed("history service", "", unsupported("Recorder supervisor lifecycle is not included in this checkpoint"))
}

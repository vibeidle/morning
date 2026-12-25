package childprocess

type startOptions struct {
	allowBreakaway bool
}

// Option configures how Start launches a child process.
type Option func(*startOptions)

// WithAllowBreakaway allows the child process to spawn breakaway descendants
// that outlive the Windows Job Object. On Unix platforms it is a no-op.
func WithAllowBreakaway() Option {
	return func(o *startOptions) {
		o.allowBreakaway = true
	}
}

func applyStartOptions(opts []Option) startOptions {
	var cfg startOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

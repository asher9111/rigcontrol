package viewer

// Launcher opens another viewer window as a separate process.
type Launcher interface{ Open(args ...string) error }

package headless

import "github.com/nexusriot/s3duck-tui/internal/model"

// explain turns an error into the line a command prints.
func explain(err error) string { return model.ExplainShort(err) }

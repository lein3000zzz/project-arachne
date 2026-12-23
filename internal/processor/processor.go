package processor

import (
	"context"
	"web-crawler/internal/domain/config"
)

type Processor interface {
	SendTask(task *config.Task) error
	StartTaskConsumer()
	GetTasksChan() <-chan *config.Task
	StartRunConsumer()
	StopProcessor(ctx context.Context) error
	GetRunsChan() <-chan *config.Run
}

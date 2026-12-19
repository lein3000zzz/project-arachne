package app

import (
	"context"
	"strings"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/chunker"
	"web-crawler/internal/documents"
	"web-crawler/internal/embedding"
	"web-crawler/internal/indexing"
	"web-crawler/internal/networker"
	"web-crawler/internal/networker/sugaredworker"
	"web-crawler/internal/pages"
	"web-crawler/internal/platform"
	"web-crawler/internal/processor"
	"web-crawler/internal/processor/queue"
	"web-crawler/internal/runs"
	"web-crawler/internal/turns"
	"web-crawler/internal/uploads"
	"web-crawler/internal/utils"
	"web-crawler/internal/vectorstore"
	"web-crawler/internal/webcrawler"
	"web-crawler/internal/webcrawler/cache"
	"web-crawler/internal/webcrawler/runstates"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lein3000zzz/vault-config-manager/pkg/manager"
	"github.com/twmb/franz-go/pkg/kgo"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
)

const (
	minLiteRunQueueBuffer  = 256
	minLiteTaskQueueBuffer = 4096
)

var _ runs.Producer = (*QueueRunsProducer)(nil)

// QueueRunsProducer adapts a queue.Queue to runs.Producer so search and
// crawler share an in-process runs queue without Kafka.
type QueueRunsProducer struct {
	q queue.Queue
}

func NewQueueRunsProducer(q queue.Queue) *QueueRunsProducer {
	return &QueueRunsProducer{q: q}
}

func (p *QueueRunsProducer) ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	results := make(kgo.ProduceResults, len(rs))
	for i, r := range rs {
		var value []byte
		if r != nil {
			value = r.Value
		}

		results[i] = kgo.ProduceResult{
			Record: r,
			Err:    p.q.Produce(ctx, value),
		}
	}

	return results
}

func LiteRunQueueBuffer(cfg appconfig.Config) int {
	return max(cfg.Queue.ChannelBuffer, minLiteRunQueueBuffer)
}

// LiteTaskQueueBuffer sizes the in-process task channel above MaxLinks so crawl
// workers fanning out discovered links do not stall waiting on themselves.
func LiteTaskQueueBuffer(cfg appconfig.Config) int {
	return max(cfg.Queue.ChannelBuffer, cfg.CrawlAPI.MaxLinks, minLiteTaskQueueBuffer)
}

type LiteCrawlerDeps struct {
	Logger     *zap.SugaredLogger
	Cfg        appconfig.Config
	SM         manager.SecretManager
	TP         *tracesdk.TracerProvider
	DB         *pgxpool.Pool
	Embedder   *embedding.OpenAIClient
	Store      *vectorstore.Milvus
	Dimension  int
	RunsQueue  queue.Queue
	TasksQueue queue.Queue
}

// InitLiteCrawler wires the crawler onto shared in-process queues and
// already-initialized DB, embedder, and vector store handles.
func InitLiteCrawler(deps LiteCrawlerDeps) *CrawlerApp {
	logger := deps.Logger
	cfg := deps.Cfg
	sm := deps.SM
	db := deps.DB

	redisURI, err := sm.GetSecretStringFromConfig("REDIS_URI")
	if err != nil || strings.TrimSpace(redisURI) == "" {
		logger.Fatal("REDIS_URI is missing")
	}

	redisPassword, _ := sm.GetSecretStringFromConfig("REDIS_PASSWORD")

	pageRepo := pages.NewPostgresRepo(logger, db)
	runStore := runs.NewStore(logger, db, cfg.RunState.SlotLease.Std())

	redisRunStateClient := initRedisClient(logger, redisURI, redisPassword, redisDBRunState, cfg)

	nodeID, err := utils.GenerateID()
	if err != nil {
		logger.Fatal("Error generating node ID:", err)
	}

	runStateManager := runstates.NewRedisRunStateManager(redisRunStateClient, logger, nodeID, cfg.RunState.TTL.Std())
	processorQueue := processor.NewTaskProcessorKafka(logger, deps.TasksQueue, deps.RunsQueue, runStateManager)

	fetcher := uploads.NewFetcher(networker.NewNetworker(logger, cfg.Crawler.UserAgent, cfg.Crawler.FetchTimeout.Std()), db)
	contentParser := initParser(logger, cfg.Crawler.ParserEngine)
	documentSink := initLiteDocumentSink(logger, cfg, sm, redisURI, redisPassword, runStore, db, deps.Embedder, deps.Store, deps.Dimension, nodeID)

	redisPagesCacheClient := initRedisClient(logger, redisURI, redisPassword, redisDBPageCache, cfg)
	redisRobotsCacheClient := initRedisClient(logger, redisURI, redisPassword, redisDBRobotsCache, cfg)

	redisPagesCache := cache.NewRedisCache(redisPagesCacheClient, logger)
	redisRobotsCache := cache.NewRedisCache(redisRobotsCacheClient, logger)

	extraWorker, errRod := sugaredworker.NewExtraRodParser(logger, cfg.Crawler.UserAgent)
	if errRod != nil {
		logger.Fatal("Error initializing extra worker parser:", errRod)
	}

	crawler := webcrawler.NewCrawlerRepo(logger, contentParser, fetcher, extraWorker, redisPagesCache, redisRobotsCache, runStateManager, documentSink, runStore, cfg)

	if reader := platform.NewDocumentReader(logger, cfg, sm); reader != nil {
		crawler.ReadsDocuments(reader)
	}

	initGraphSchema(logger, pageRepo, documentSink, crawler.Excluded, cfg.Crawler.Exclude)

	return NewCrawlerApp(logger, crawler, pageRepo, processorQueue, runStateManager, runStore, deps.TP, cfg)
}

func initLiteDocumentSink(
	logger *zap.SugaredLogger,
	cfg appconfig.Config,
	sm manager.SecretManager,
	redisURI, redisPassword string,
	progress indexing.Progress,
	db *pgxpool.Pool,
	embedder *embedding.OpenAIClient,
	store *vectorstore.Milvus,
	dimension int,
	owner string,
) documents.Sink {
	textChunker, err := chunker.NewParagraphChunker(chunker.Settings{
		MaxRunes:         cfg.Chunker.MaxRunes,
		OverlapRunes:     cfg.Chunker.OverlapRunes,
		MinDocumentRunes: cfg.Chunker.MinDocumentRunes,
	})
	if err != nil {
		logger.Fatal("Error initializing chunker:", err)
	}

	logger.Infow("Indexing ready",
		"chunker", textChunker.Fingerprint(),
		"model", embedder.Model(),
		"dimension", dimension,
		"collection", store.Collection(),
	)

	hashClient := initRedisClient(logger, redisURI, redisPassword, redisDBDocumentHashes, cfg)
	hashes := indexing.NewRedisHashStore(hashClient, cfg.Cache.DocumentHashTTL.Std())

	chunking := indexing.NewChunkingSink(logger, textChunker, hashes, indexing.NewVectorSink(embedder, store))

	if reviewer := platform.NewReviewer(logger, cfg, sm, store, db); reviewer != nil {
		chunking.Gated(reviewer.Waits(turns.NewWaiter(logger, db)))
	}

	return indexing.NewQueuedSink(logger, chunking, indexing.NewPostgresQueue(db), progress, indexing.QueuedConfig{
		Workers:        cfg.Indexer.Workers,
		Capacity:       cfg.Indexer.QueueSize,
		EnqueueTimeout: cfg.Indexer.EnqueueTimeout.Std(),
		Owner:          owner,
	})
}

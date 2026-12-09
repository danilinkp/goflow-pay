package config

import (
	"log"
	"os"
	"time"

	"github.com/ilyakaznacheev/cleanenv"
	"github.com/joho/godotenv"
)

type Config struct {
	Env              string      `yaml:"env" env:"ENV" env-default:"local"`
	ReadOnly         bool        `yaml:"read_only" env:"READ_ONLY" env-default:"false"`
	HTTPServer       HTTPServer  `yaml:"http_server"`
	Log              LogConfig   `yaml:"log"`
	GRPCClients      GRPCClients `yaml:"grpc_clients"`
	JWTPublicKeyPath string      `env:"JWT_PUBLIC_KEY_PATH"`
	BootstrapToken   string      `env:"BOOTSTRAP_TOKEN"`
}

type HTTPServer struct {
	Address     string        `yaml:"address" env-default:"0.0.0.0:8080"`
	Timeout     time.Duration `yaml:"timeout" env:"GATEWAY_HTTP_TIMEOUT" env-default:"4s"`
	IdleTimeout time.Duration `yaml:"idle_timeout" env-default:"60s"`
}

type LogConfig struct {
	Level  string `yaml:"level"  env:"LOG_LEVEL" env-default:"info"`
	Output string `yaml:"output" env-default:"stdout"`
	File   string `yaml:"file"`
}

type GRPCClients struct {
	AuthAddress        string        `yaml:"auth_address" env:"GRPC_AUTH_ADDRESS" env-default:"auth_service:50051"`
	AccountAddress     string        `yaml:"account_address" env:"GRPC_ACCOUNT_ADDRESS" env-default:"account_service:50051"`
	TransactionAddress string        `yaml:"transaction_address" env:"GRPC_TRANSACTION_ADDRESS" env-default:"transaction_service:50051"`
	Timeout            time.Duration `yaml:"timeout" env:"GATEWAY_GRPC_TIMEOUT" env-default:"3s"`
}

func MustLoad() *Config {
	_ = godotenv.Load()

	configPath := os.Getenv("CONFIG_PATH")
	if configPath == "" {
		configPath = "config/local.yaml"
	}

	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		log.Fatalf("config file %s does not exist", configPath)
	}

	var cfg Config
	if err := cleanenv.ReadConfig(configPath, &cfg); err != nil {
		log.Fatalf("cannot read config: %v", err)
	}

	return &cfg
}

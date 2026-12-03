package services

import (
	"middleware-panel/models"
	"middleware-panel/repository"
)

// ExchangeRateService membaca log & transaksi kurs KMK. Penerimaan kurs (upload) diteruskan Panel ke
// webhook Engine agar melalui satu jalur yang sama: log → antrean SAP → transaksi.
type ExchangeRateService interface {
	GetLogsPaged(f repository.ExchangeRateFilter) ([]models.ExchangeRateLog, int64, error)
	GetTransactionsPaged(f repository.ExchangeRateFilter) ([]models.ExchangeRateTransaction, int64, error)
	GetKMKNumbers() ([]string, error)
	GetSummary() (models.ExchangeRateSummary, error)
}

type exchangeRateService struct {
	repo repository.ExchangeRateRepository
}

func NewExchangeRateService(repo repository.ExchangeRateRepository) ExchangeRateService {
	return &exchangeRateService{repo: repo}
}

func (s *exchangeRateService) GetLogsPaged(f repository.ExchangeRateFilter) ([]models.ExchangeRateLog, int64, error) {
	return s.repo.GetLogsPaged(f)
}

func (s *exchangeRateService) GetTransactionsPaged(f repository.ExchangeRateFilter) ([]models.ExchangeRateTransaction, int64, error) {
	return s.repo.GetTransactionsPaged(f)
}

func (s *exchangeRateService) GetKMKNumbers() ([]string, error) {
	return s.repo.GetKMKNumbers()
}

func (s *exchangeRateService) GetSummary() (models.ExchangeRateSummary, error) {
	return s.repo.GetSummary()
}

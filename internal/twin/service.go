package twin

import (
	"errors"
	"fmt"
	"sync"
)

var (
	ErrAssetExists   = errors.New("asset already exists")
	ErrAssetNotFound = errors.New("asset not found")
)

type Service struct {
	mu     sync.RWMutex
	assets map[string]Asset
	latest map[string]Result
}

func NewService() *Service {
	return &Service{
		assets: make(map[string]Asset),
		latest: make(map[string]Result),
	}
}

func (s *Service) RegisterAsset(asset Asset) error {
	if err := asset.Validate(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.assets[asset.ID]; exists {
		return ErrAssetExists
	}
	s.assets[asset.ID] = asset
	return nil
}

func (s *Service) RecordMeasurement(measurement Measurement) (Result, error) {
	if err := measurement.Validate(); err != nil {
		return Result{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	asset, exists := s.assets[measurement.AssetID]
	if !exists {
		return Result{}, fmt.Errorf("%w: %s", ErrAssetNotFound, measurement.AssetID)
	}

	result := Evaluate(asset, measurement)
	s.latest[measurement.AssetID] = result
	return result, nil
}

func (s *Service) Latest(assetID string) (Result, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, exists := s.assets[assetID]; !exists {
		return Result{}, fmt.Errorf("%w: %s", ErrAssetNotFound, assetID)
	}
	result, exists := s.latest[assetID]
	if !exists {
		return Result{}, errors.New("no measurements recorded")
	}
	return result, nil
}

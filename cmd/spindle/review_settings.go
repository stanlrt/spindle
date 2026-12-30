package main

import (
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/review"
)

// reviewSettings reads the settings of the review commands from the layered
// config of the repository at root.
func reviewSettings(root string) (review.Settings, error) {
	cfg, _, err := config.Load(root)
	if err != nil {
		return review.Settings{}, err
	}
	return review.Settings{ContextCap: cfg.Review.ContextCap, InstructionFiles: cfg.Review.InstructionFiles}, nil
}

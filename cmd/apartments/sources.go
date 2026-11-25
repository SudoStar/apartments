package main

// Listing portals register themselves on import. To add a portal, implement
// source.Source in its own package and add a blank import here.
import (
	_ "apartments/internal/source/derstandard"
	_ "apartments/internal/source/immobilienscout24"
	_ "apartments/internal/source/willhaben"
)

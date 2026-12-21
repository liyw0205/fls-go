package legacyimport

import "sort"

// notMigratedItems lists every legacy storage unit the importer deliberately
// leaves behind. It is derived from the inventory specs so the report and the
// inventory stay in sync.
func notMigratedItems() []NotMigratedItem {
	items := make([]NotMigratedItem, 0)
	for _, spec := range inventorySpecs {
		if spec.policy == "not_migrated" {
			items = append(items, NotMigratedItem{Path: spec.path, Reason: spec.reason})
		}
	}
	for _, directory := range inventoryDirectories {
		items = append(items, NotMigratedItem{Path: directory, Reason: "legacy_receipts_not_replayed_or_resigned"})
	}
	return items
}

// manualSettingKeys derives the legacy config keys that still require manual
// configuration in fls-go: every key present in the legacy config that is not
// migrated by the JSON importer, the runtime settings importer, or the
// notification-channel import. Secrets are reported by key name only.
func manualSettingKeys(configKeys []string) []string {
	if len(configKeys) == 0 {
		return nil
	}
	migrated := map[string]bool{
		// notification channels and defaults handled by parseLegacyConfig
		"notify_items": true, "notify_default_ids": true,
		"task_types": true, // Imported by the opt-in runtime settings importer.
	}
	for _, rule := range settingRules {
		migrated[rule.key] = true
	}
	keys := make([]string, 0, len(configKeys))
	seen := make(map[string]bool, len(configKeys))
	for _, key := range configKeys {
		if key == "" || migrated[key] || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Older completed imports did not store migration notes. Derive missing fields
// from the already-read, hash-matched source without rewriting their ledger.
func withMigrationNotes(report Report, input source) Report {
	if report.NotMigrated == nil {
		report.NotMigrated = notMigratedItems()
	}
	if report.ManualSettings == nil {
		report.ManualSettings = manualSettingKeys(input.configKeys)
	}
	return report
}

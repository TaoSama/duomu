//go:build !linux && !darwin

package duomu

func migrateService(role, exe, dataDir string) (serviceMigrationState, error) {
	return serviceNotManaged, nil
}

package database

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"net/url"
)

var schemaMigrations = []migration{
	{initialSQL}, {competitionsSQL}, {runtimeSQL}, {questionLibrarySQL},
	{attachmentsSQL}, {stagedPackagesSQL}, {packageUploadsSQL}, {subtaskResourcesSQL},
	{questionSourcesSQL}, {solutionDocumentsSQL}, {attachmentUploadsSQL}, {runtimeBindingsSQL},
	{questionTaxonomySQL}, {questionTypeHierarchySQL}, {knowledgePointsSQL}, {knowledgeOwnershipSQL},
	{difficultiesSQL}, {subtaskDifficultySQL}, {independentKnowledgePointsSQL}, {subtaskFlagTextSQL},
	{resetSubtaskFlagsSQL}, {userRolesSQL}, {libraryFlagSyncSQL}, {competitionQuestionReferencesSQL},
	{questionResourcesSQL}, {questionResourceHistorySQL}, {questionResourceManifestSQL}, {manifestDifficultyNumbersSQL}, {taxonomyOrderSQL}, {nineDifficultyLevelsSQL}, {questionInstanceOriginsSQL}, {instanceFileCleanupSQL},
	{registrationProfilesSQL},
}

func Open(path, platformID string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Rebuilding users must preserve all referencing rows, including cascading children.
	if _, err = db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		db.Close()
		return nil, err
	}
	if err = migrate(db, platformID, schemaMigrations); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

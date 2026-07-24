package models

// DevFocusCategories is the role family used by /stats/dev/* endpoints.
var DevFocusCategories = []string{
	"SOFTWARE_DEVELOPER",
	"SOFTWARE_ARCHITECT",
	"FULLSTACK_DEVELOPER",
	"BACKEND_DEVELOPER",
	"FRONTEND_DEVELOPER",
	"DEVOPS_ENGINEER",
	"DATA_ENGINEER",
	"DATA_SCIENTIST",
	"MACHINE_LEARNING_ENGINEER",
	"EMBEDDED_SYSTEMS_DEVELOPER",
	"MOBILE_DEVELOPER",
	"CLOUD_ENGINEER",
	"CLOUD_SOLUTIONS_ARCHITECT",
	"SITE_RELIABILITY_ENGINEER",
	"QA_ENGINEER",
	"SOFTWARE_TEST_ENGINEER",
	"AUTOMATION_TESTER",
	"DEVSECOPS_ENGINEER",
	"BLOCKCHAIN_DEVELOPER",
	"GAME_DEVELOPER",
}

// TechSkillWhitelistNorm are lowercase must-skill labels kept in Dev skill charts.
// Soft-skill noise (communication, project management, …) is dropped.
var TechSkillWhitelistNorm = []string{
	"java", "c#", "c++", ".net", "python", "typescript", "javascript", "go", "golang",
	"kotlin", "rust", "swift", "php", "ruby", "scala",
	"spring", "spring boot", "react", "angular", "vue", "vue.js", "node.js", "nodejs",
	"docker", "kubernetes", "k8s", "aws", "azure", "gcp", "terraform", "ansible",
	"sql", "postgresql", "postgres", "mysql", "mongodb", "redis", "kafka", "elasticsearch",
	"linux", "graphql", "rest", "ci/cd", "jenkins", "gitlab", "github actions",
	"flutter", "react native", "next.js", "django", "fastapi", ".net core", "asp.net",
}

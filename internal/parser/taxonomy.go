package parser

import "strings"

// skillTaxonomy maps a canonical skill name to its lowercase aliases. The canonical name
// itself always counts as an alias. Keep the canonical names in line with
// models.TechSkillWhitelistNorm (compared in lower case) so the Dev skill charts see them.
var skillTaxonomy = map[string][]string{
	// Languages
	"Go":          {"golang", "go lang", "go-lang"},
	"Java":        {"java se", "core java"},
	"Kotlin":      nil,
	"Scala":       nil,
	"Python":      {"python3", "python 3"},
	"JavaScript":  {"js", "ecmascript", "es6", "vanilla js"},
	"TypeScript":  {"ts"},
	"C":           nil,
	"C++":         {"cpp", "c plus plus"},
	"C#":          {"csharp", "c sharp"},
	"Rust":        nil,
	"Ruby":        nil,
	"PHP":         nil,
	"Swift":       nil,
	"Objective-C": {"objective c", "objc"},
	"Dart":        nil,
	"R":           nil,
	"MATLAB":      nil,
	"Perl":        nil,
	"Bash":        {"shell scripting", "shell script", "bash scripting"},
	"PowerShell":  nil,
	"SQL":         nil,
	"PL/SQL":      {"plsql"},
	"T-SQL":       {"tsql", "transact-sql"},
	"ABAP":        nil,
	"HTML":        {"html5"},
	"CSS":         {"css3"},
	"Sass":        {"scss"},

	// Frameworks and libraries
	".NET":             {"dotnet", ".net core", ".net framework", "dot net", "net core"},
	"ASP.NET":          {"asp.net core", "asp.net mvc", "asp net"},
	"Spring":           {"spring framework"},
	"Spring Boot":      {"springboot", "spring-boot"},
	"Hibernate":        nil,
	"Node.js":          {"node", "nodejs", "node js"},
	"Express":          {"express.js", "expressjs"},
	"React":            {"reactjs", "react.js", "react js"},
	"React Native":     nil,
	"Angular":          {"angularjs", "angular.js"},
	"Vue.js":           {"vue", "vuejs", "vue js"},
	"Next.js":          {"nextjs", "next js"},
	"Django":           nil,
	"Flask":            nil,
	"FastAPI":          {"fast api"},
	"Ruby on Rails":    {"rails", "ror"},
	"Laravel":          nil,
	"Symfony":          nil,
	"Tailwind CSS":     {"tailwind", "tailwindcss"},
	"Flutter":          nil,
	"TensorFlow":       nil,
	"PyTorch":          nil,
	"scikit-learn":     {"sklearn", "scikit learn"},
	"Pandas":           nil,
	"NumPy":            nil,
	"Spark":            {"apache spark", "pyspark"},
	"Hadoop":           {"apache hadoop"},
	"Airflow":          {"apache airflow"},
	"Kafka":            {"apache kafka"},
	"RabbitMQ":         nil,
	"GraphQL":          nil,
	"gRPC":             nil,
	"REST":             {"rest api", "rest apis", "restful", "restful api", "restful apis", "restful services"},
	"Microservices":    {"microservice", "micro services", "microservice architecture", "microservices architecture"},
	"Selenium":         nil,
	"Cypress":          nil,
	"Playwright":       nil,
	"JUnit":            nil,
	"Maven":            nil,
	"Gradle":           nil,
	"Machine Learning": {"ml"},
	"Deep Learning":    {"dl"},
	"LLM":              {"llms", "large language models", "large language model"},

	// Data stores
	"PostgreSQL":      {"postgres", "postgre", "postgre sql", "psql"},
	"MySQL":           nil,
	"MariaDB":         nil,
	"Oracle":          nil, // alone not necessarily the database
	"Oracle Database": {"oracle db"},
	"NoSQL":           {"nosql databases", "nosql database", "nosql db"},
	"SQL Server":      {"mssql", "ms sql", "ms sql server", "microsoft sql server"},
	"MongoDB":         {"mongo", "mongo db"},
	"Redis":           nil,
	"Elasticsearch":   {"elastic search", "elastic"},
	"Snowflake":       nil,
	"Databricks":      nil,
	"dbt":             nil,

	// Platforms, infrastructure, tooling
	"Docker":          nil,
	"Kubernetes":      {"k8s", "kube"},
	"OpenShift":       {"red hat openshift"},
	"Helm":            nil,
	"Terraform":       nil,
	"Ansible":         nil,
	"AWS":             {"amazon web services"},
	"Azure":           {"microsoft azure", "ms azure"},
	"GCP":             {"google cloud", "google cloud platform"},
	"Linux":           nil,
	"Windows Server":  nil,
	"VMware":          nil,
	"Git":             nil,
	"GitHub":          nil,
	"GitLab":          nil,
	"GitHub Actions":  nil,
	"GitLab CI":       {"gitlab ci/cd", "gitlab-ci"},
	"Jenkins":         nil,
	"CI/CD":           {"cicd", "ci-cd", "ci / cd", "continuous integration", "continuous delivery", "continuous deployment"},
	"Prometheus":      nil,
	"Grafana":         nil,
	"TCP/IP":          nil,
	"Jira":            nil,
	"Confluence":      nil,
	"Scrum":           nil,
	"Agile":           {"agile methods", "agile methodologies", "agile development"},
	"SAP":             nil,
	"SAP S/4HANA":     {"s/4hana", "s4hana", "sap s4hana", "s/4 hana", "sap s/4 hana"},
	"SAP FI/CO":       {"fi/co", "sap fico"},
	"UX/UI":           {"ui/ux", "ux / ui", "ui / ux"},
	"A/B Testing":     {"a/b tests", "a/b-testing"},
	"R&D":             nil,
	"Azure DevOps":    nil,
	"AWS Lambda":      nil,
	"Kafka Streams":   nil,
	"Terraform Cloud": nil,
	"Docker Compose":  {"docker-compose"},
	"Camunda":         nil,
	"BPMN":            {"bpmn 2.0"},
	"Figma":           nil,
	"Adobe XD":        nil,
	"OutSystems":      nil,
	"Spring Cloud":    nil,
	"Azure Functions": nil,
	"Amazon S3":       {"aws s3", "s3"},
	"Amazon EKS":      {"aws eks", "eks"},
	"AKS":             {"azure kubernetes service"},
	"GKE":             {"google kubernetes engine"},
	"Power Platform":  {"microsoft power platform"},
	"ServiceNow":      nil,
	"Keycloak":        nil,
	"OpenAPI":         {"swagger"},
	"Salesforce":      nil,
	"Power BI":        {"powerbi"},
	"Tableau":         nil,
	"Android":         nil,
	"iOS":             nil,
}

// ambiguousSkillAliases are aliases that are ordinary words (or too short) to be found
// inside a sentence; they only count when they make up a whole skill entry.
var ambiguousSkillAliases = map[string]bool{
	"go": true, "c": true, "r": true, "ts": true, "js": true, "ml": true, "dl": true,
	"rest": true, "spring": true, "swift": true, "rust": true, "node": true, "express": true,
	"elastic": true, "dart": true, "kube": true, "mongo": true, "vue": true, "rails": true,
	"ror": true, "agile": true, "oracle": true, "es6": true, "psql": true, "git": true,
	"helm": true, "flask": true, "tableau": true, "spark": true, "ruby": true, "scala": true,
	"s3": true, "eks": true,
}

// caseSensitiveSkills are matched with their exact spelling before the case-insensitive
// aliases: "SWIFT" in capitals is the banking network (with SEPA), not the language.
var caseSensitiveSkills = map[string]string{
	"SWIFT": "SWIFT",
}

// languageWords maps names of spoken languages (English, German, French, Italian) to
// the English name. They match as whole words, or as the start of a compound with one of
// languageSuffixes ("Deutschkenntnisse", "deutschsprachig"), never inside other words
// ("Deutsches Arbeitsrecht" is no language). Multi-word names come first.
var languageWords = []struct {
	word  string
	canon string
}{
	{"swiss german", "Swiss German"},
	{"schweizerdeutsch", "Swiss German"},
	{"hochdeutsch", "German"},
	{"german", "German"},
	{"deutsch", "German"},
	{"allemand", "German"},
	{"tedesco", "German"},
	{"english", "English"},
	{"englisch", "English"},
	{"anglais", "English"},
	{"inglese", "English"},
	{"french", "French"},
	{"französisch", "French"},
	{"franzoesisch", "French"},
	{"français", "French"},
	{"francais", "French"},
	{"française", "French"},
	{"francaise", "French"},
	{"francese", "French"},
	{"italian", "Italian"},
	{"italienisch", "Italian"},
	{"italien", "Italian"},
	{"italiano", "Italian"},
	{"spanish", "Spanish"},
	{"spanisch", "Spanish"}, //nolint:misspell // German word
	{"espagnol", "Spanish"},
	{"portuguese", "Portuguese"},
	{"portugiesisch", "Portuguese"},
	{"dutch", "Dutch"},
	{"niederländisch", "Dutch"},
	{"polish", "Polish"},
	{"polnisch", "Polish"},
	{"russian", "Russian"},
	{"russisch", "Russian"},
	{"chinese", "Chinese"},
	{"mandarin", "Chinese"},
	{"chinesisch", "Chinese"},
	{"japanese", "Japanese"},
	{"japanisch", "Japanese"},
	{"arabic", "Arabic"},
	{"arabisch", "Arabic"},
	{"turkish", "Turkish"},
	{"türkisch", "Turkish"},
	{"romansh", "Romansh"},
	{"rätoromanisch", "Romansh"},
}

// languageSuffixes may follow a language name inside one word.
var languageSuffixes = []string{"kenntnis", "sprach", "-sprachig", "-speaking", "speaking"}

// languageContextWords may stand next to a language in an entry that is only about the
// language: levels and phrases such as "fluent", "in Wort und Schrift", "langue". An
// entry with any other word ("German labour law") is no language entry.
var languageContextWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a1 a2 b1 b2 c1 c2 native fluent fluently fluency business
		verhandlungssicher verhandlungssichere fliessend fließend fliessende fließende sehr gut gute
		guter gutes good very excellent ausgezeichnete ausgezeichnet hervorragende kenntnisse
		kenntnis skills knowledge in word and writing written spoken wort und schrift mündlich
		schriftlich stilsicher stilsichere stilsicheres fehlerfrei fehlerfreie fehlerfreies
		korrekt korrekte level niveau mindestens at least mother tongue muttersprache
		muttersprachlich muttersprachliche required plus von vorteil advantage an asset de la le
		langue maîtrise courant courante parlé écrit et is a of the both sowie oder or
		proficiency proficient working basic basics grundkenntnisse speaker speaking sprachig
		sprache sprachen language languages`) {
		languageContextWords[w] = true
	}
}

// languageCodes are ISO 639-1 codes accepted as a whole entry of the languages field.
// "IT" in capitals is information technology, never Italian (see NormalizeLanguages).
var languageCodes = map[string]string{
	"de": "German", "en": "English", "fr": "French", "it": "Italian", "es": "Spanish",
	"pt": "Portuguese", "nl": "Dutch", "rm": "Romansh",
}

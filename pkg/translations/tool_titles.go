package translations

import "strings"

// ToolTitleLanguageEnv is the environment variable that selects a static
// language pack for user-facing tool titles.
const ToolTitleLanguageEnv = "GITHUB_MCP_TOOL_TITLE_LANGUAGE"

type localizedToolTitle struct {
	es string
	fr string
}

var localizedToolTitles = map[string]localizedToolTitle{
	"TOOL_ACTIONS_GET_USER_TITLE":                                  {es: "Obtener detalles de recursos de GitHub Actions (flujos de trabajo, ejecuciones, trabajos y artefactos)", fr: "Obtenir des détails sur les ressources GitHub Actions (workflows, exécutions, tâches et artefacts)"},
	"TOOL_ACTIONS_LIST_USER_TITLE":                                 {es: "Listar los flujos de trabajo de GitHub Actions de un repositorio", fr: "Lister les workflows GitHub Actions d’un dépôt"},
	"TOOL_ACTIONS_RUN_TRIGGER_USER_TITLE":                          {es: "Activar acciones de flujos de trabajo de GitHub Actions", fr: "Déclencher des actions de workflow GitHub Actions"},
	"TOOL_ADD_COMMENT_TO_PENDING_REVIEW_USER_TITLE":                {es: "Añadir un comentario a la revisión pendiente más reciente del pull request", fr: "Ajouter un commentaire à la dernière révision en attente de la pull request"},
	"TOOL_ADD_ISSUE_COMMENT_REACTION_USER_TITLE":                   {es: "Añadir una reacción al comentario de un issue o pull request", fr: "Ajouter une réaction au commentaire d’un issue ou d’une pull request"},
	"TOOL_ADD_ISSUE_COMMENT_USER_TITLE":                            {es: "Añadir un comentario a un issue o pull request", fr: "Ajouter un commentaire à un issue ou une pull request"},
	"TOOL_ADD_ISSUE_REACTION_USER_TITLE":                           {es: "Añadir una reacción a un issue o pull request", fr: "Ajouter une réaction à un issue ou une pull request"},
	"TOOL_ADD_PULL_REQUEST_REVIEW_COMMENT_REACTION_USER_TITLE":     {es: "Añadir una reacción al comentario de revisión del pull request", fr: "Ajouter une réaction au commentaire de révision de la pull request"},
	"TOOL_ADD_PULL_REQUEST_REVIEW_COMMENT_USER_TITLE":              {es: "Añadir un comentario de revisión al pull request", fr: "Ajouter un commentaire de révision à la pull request"},
	"TOOL_ADD_REPLY_TO_PULL_REQUEST_COMMENT_USER_TITLE":            {es: "Responder a un comentario del pull request", fr: "Répondre à un commentaire de pull request"},
	"TOOL_ADD_SUB_ISSUE_USER_TITLE":                                {es: "Añadir un sub-issue", fr: "Ajouter un sous-issue"},
	"TOOL_ASSIGN_COPILOT_TO_ISSUE_USER_TITLE":                      {es: "Asignar Copilot a un issue", fr: "Assigner Copilot à un issue"},
	"TOOL_ASSIGN_COPILOT_TO_ISSUE_WITH_INTENT_USER_TITLE":          {es: "Asignar Copilot a un issue con instrucciones", fr: "Assigner Copilot à un issue avec une intention"},
	"TOOL_CREATE_BRANCH_USER_TITLE":                                {es: "Crear una rama", fr: "Créer une branche"},
	"TOOL_CREATE_ISSUE_USER_TITLE":                                 {es: "Crear un issue", fr: "Créer un issue"},
	"TOOL_CREATE_OR_UPDATE_FILE_USER_TITLE":                        {es: "Crear o actualizar un archivo", fr: "Créer ou mettre à jour un fichier"},
	"TOOL_CREATE_PULL_REQUEST_REVIEW_USER_TITLE":                   {es: "Crear una revisión del pull request", fr: "Créer une révision de pull request"},
	"TOOL_CREATE_PULL_REQUEST_USER_TITLE":                          {es: "Abrir un nuevo pull request", fr: "Ouvrir une nouvelle pull request"},
	"TOOL_CREATE_REPOSITORY_RULESET_USER_TITLE":                    {es: "Crear un conjunto de reglas del repositorio", fr: "Créer un ensemble de règles du dépôt"},
	"TOOL_CREATE_REPOSITORY_USER_TITLE":                            {es: "Crear un repositorio", fr: "Créer un dépôt"},
	"TOOL_CUSTOM_PROPERTIES_READ_USER_TITLE":                       {es: "Leer propiedades personalizadas", fr: "Lire les propriétés personnalisées"},
	"TOOL_CUSTOM_PROPERTIES_WRITE_USER_TITLE":                      {es: "Establecer propiedades personalizadas", fr: "Définir les propriétés personnalisées"},
	"TOOL_DELETE_FILE_USER_TITLE":                                  {es: "Eliminar un archivo", fr: "Supprimer un fichier"},
	"TOOL_DELETE_PENDING_PULL_REQUEST_REVIEW_USER_TITLE":           {es: "Eliminar la revisión pendiente del pull request", fr: "Supprimer la révision en attente de la pull request"},
	"TOOL_DELETE_REPOSITORY_USER_TITLE":                            {es: "Eliminar un repositorio", fr: "Supprimer un dépôt"},
	"TOOL_DISCUSSION_COMMENT_WRITE_USER_TITLE":                     {es: "Administrar comentarios de debates", fr: "Gérer les commentaires de discussion"},
	"TOOL_DISMISS_NOTIFICATION_USER_TITLE":                         {es: "Descartar una notificación", fr: "Ignorer une notification"},
	"TOOL_ENABLE_PULL_REQUEST_AUTO_MERGE_USER_TITLE":               {es: "Habilitar la fusión automática del pull request", fr: "Activer la fusion automatique de la pull request"},
	"TOOL_FIND_DUPLICATE_USER_TITLE":                               {es: "Buscar issues duplicados", fr: "Rechercher des issues en double"},
	"TOOL_FORK_REPOSITORY_USER_TITLE":                              {es: "Crear un fork del repositorio", fr: "Créer un fork du dépôt"},
	"TOOL_GET_CODE_QUALITY_FINDING_USER_TITLE":                     {es: "Obtener un hallazgo de calidad del código", fr: "Obtenir une anomalie de qualité du code"},
	"TOOL_GET_CODE_SCANNING_ALERT_USER_TITLE":                      {es: "Obtener una alerta de análisis de código", fr: "Obtenir une alerte d’analyse du code"},
	"TOOL_GET_COMMITS_USER_TITLE":                                  {es: "Obtener detalles de los commits", fr: "Obtenir les détails des commits"},
	"TOOL_GET_DEPENDABOT_ALERT_USER_TITLE":                         {es: "Obtener una alerta de Dependabot", fr: "Obtenir une alerte Dependabot"},
	"TOOL_GET_DISCUSSION_COMMENTS_USER_TITLE":                      {es: "Obtener comentarios del debate", fr: "Obtenir les commentaires de discussion"},
	"TOOL_GET_DISCUSSION_USER_TITLE":                               {es: "Obtener un debate", fr: "Obtenir une discussion"},
	"TOOL_GET_FILE_BLAME_USER_TITLE":                               {es: "Obtener información de atribución del archivo", fr: "Obtenir les informations de traçabilité du fichier"},
	"TOOL_GET_FILE_CONTENTS_USER_TITLE":                            {es: "Obtener el contenido de un archivo o directorio", fr: "Obtenir le contenu d’un fichier ou d’un répertoire"},
	"TOOL_GET_GLOBAL_SECURITY_ADVISORY_USER_TITLE":                 {es: "Obtener un aviso de seguridad global", fr: "Obtenir un avis de sécurité global"},
	"TOOL_GET_JOB_LOGS_CONSOLIDATED_USER_TITLE":                    {es: "Obtener registros de trabajos de flujos de trabajo de GitHub Actions", fr: "Obtenir les journaux des tâches de workflow GitHub Actions"},
	"TOOL_GET_LATEST_RELEASE_USER_TITLE":                           {es: "Obtener la versión más reciente", fr: "Obtenir la dernière version"},
	"TOOL_GET_ME_USER_TITLE":                                       {es: "Obtener mi perfil de usuario", fr: "Obtenir mon profil utilisateur"},
	"TOOL_GET_NOTIFICATION_DETAILS_USER_TITLE":                     {es: "Obtener detalles de la notificación", fr: "Obtenir les détails de la notification"},
	"TOOL_GET_PULL_REQUEST_USER_TITLE":                             {es: "Obtener detalles de un pull request", fr: "Obtenir les détails d’une pull request"},
	"TOOL_GET_RELEASE_BY_TAG_USER_TITLE":                           {es: "Obtener una versión por nombre de etiqueta", fr: "Obtenir une version par nom de tag"},
	"TOOL_GET_REPOSITORY_TREE_USER_TITLE":                          {es: "Obtener el árbol del repositorio", fr: "Obtenir l’arborescence du dépôt"},
	"TOOL_GET_SECRET_SCANNING_ALERT_USER_TITLE":                    {es: "Obtener una alerta de análisis de secretos", fr: "Obtenir une alerte de détection de secrets"},
	"TOOL_GET_TAG_USER_TITLE":                                      {es: "Obtener detalles de la etiqueta", fr: "Obtenir les détails du tag"},
	"TOOL_HIDE_ISSUE_COMMENT_USER_TITLE":                           {es: "Ocultar un comentario de issue", fr: "Masquer un commentaire d’issue"},
	"TOOL_HIDE_PULL_REQUEST_REVIEW_COMMENT_USER_TITLE":             {es: "Ocultar un comentario de revisión del pull request", fr: "Masquer un commentaire de révision de pull request"},
	"TOOL_HIDE_PULL_REQUEST_REVIEW_USER_TITLE":                     {es: "Ocultar una revisión del pull request", fr: "Masquer une révision de pull request"},
	"TOOL_ISSUE_ARTIFACT_READ_USER_TITLE":                          {es: "Leer artefactos de issues", fr: "Lire les artefacts d’issue"},
	"TOOL_ISSUE_ARTIFACT_WRITE_USER_TITLE":                         {es: "Escribir artefactos de issues", fr: "Écrire des artefacts d’issue"},
	"TOOL_ISSUE_DEPENDENCY_READ_USER_TITLE":                        {es: "Leer dependencias de issues", fr: "Lire les dépendances d’issue"},
	"TOOL_ISSUE_DEPENDENCY_WRITE_USER_TITLE":                       {es: "Cambiar dependencias de issues", fr: "Modifier les dépendances d’issue"},
	"TOOL_ISSUE_READ_USER_TITLE":                                   {es: "Obtener detalles del issue", fr: "Obtenir les détails de l’issue"},
	"TOOL_ISSUE_WRITE_USER_TITLE":                                  {es: "Crear o actualizar un issue o pull request", fr: "Créer ou mettre à jour un issue ou une pull request"},
	"TOOL_LIST_BRANCHES_USER_TITLE":                                {es: "Listar ramas", fr: "Lister les branches"},
	"TOOL_LIST_CODE_QUALITY_FINDINGS_USER_TITLE":                   {es: "Listar hallazgos de calidad del código", fr: "Lister les anomalies de qualité du code"},
	"TOOL_LIST_CODE_SCANNING_ALERTS_USER_TITLE":                    {es: "Listar alertas de análisis de código", fr: "Lister les alertes d’analyse du code"},
	"TOOL_LIST_COMMITS_USER_TITLE":                                 {es: "Listar commits", fr: "Lister les commits"},
	"TOOL_LIST_DEPENDABOT_ALERTS_USER_TITLE":                       {es: "Listar alertas de Dependabot", fr: "Lister les alertes Dependabot"},
	"TOOL_LIST_DISCUSSIONS_USER_TITLE":                             {es: "Listar debates", fr: "Lister les discussions"},
	"TOOL_LIST_DISCUSSION_CATEGORIES_USER_TITLE":                   {es: "Listar categorías de debate", fr: "Lister les catégories de discussion"},
	"TOOL_LIST_GLOBAL_SECURITY_ADVISORIES_USER_TITLE":              {es: "Listar avisos de seguridad globales", fr: "Lister les avis de sécurité globaux"},
	"TOOL_LIST_ISSUES_USER_TITLE":                                  {es: "Listar issues", fr: "Lister les issues"},
	"TOOL_LIST_ISSUE_FIELDS_USER_TITLE":                            {es: "Listar campos de issues", fr: "Lister les champs d’issue"},
	"TOOL_LIST_ISSUE_TYPES_USER_TITLE":                             {es: "Listar tipos de issue disponibles", fr: "Lister les types d’issue disponibles"},
	"TOOL_LIST_NOTIFICATIONS_USER_TITLE":                           {es: "Listar notificaciones", fr: "Lister les notifications"},
	"TOOL_LIST_ORG_REPOSITORY_SECURITY_ADVISORIES_USER_TITLE":      {es: "Listar avisos de seguridad de repositorios de la organización", fr: "Lister les avis de sécurité des dépôts de l’organisation"},
	"TOOL_LIST_PULL_REQUESTS_USER_TITLE":                           {es: "Listar pull requests", fr: "Lister les pull requests"},
	"TOOL_LIST_RELEASES_USER_TITLE":                                {es: "Listar versiones", fr: "Lister les versions"},
	"TOOL_LIST_REPOSITORY_COLLABORATORS_USER_TITLE":                {es: "Listar colaboradores del repositorio", fr: "Lister les collaborateurs du dépôt"},
	"TOOL_LIST_REPOSITORY_SECURITY_ADVISORIES_USER_TITLE":          {es: "Listar avisos de seguridad del repositorio", fr: "Lister les avis de sécurité du dépôt"},
	"TOOL_LIST_SECRET_SCANNING_ALERTS_USER_TITLE":                  {es: "Listar alertas de análisis de secretos", fr: "Lister les alertes de détection de secrets"},
	"TOOL_LIST_STARRED_REPOSITORIES_USER_TITLE":                    {es: "Listar repositorios destacados", fr: "Lister les dépôts favoris"},
	"TOOL_LIST_TAGS_USER_TITLE":                                    {es: "Listar etiquetas", fr: "Lister les tags"},
	"TOOL_MANAGE_NOTIFICATION_SUBSCRIPTION_USER_TITLE":             {es: "Administrar suscripciones de notificaciones", fr: "Gérer les abonnements aux notifications"},
	"TOOL_MANAGE_REPOSITORY_NOTIFICATION_SUBSCRIPTION_USER_TITLE":  {es: "Administrar la suscripción a notificaciones del repositorio", fr: "Gérer l’abonnement aux notifications du dépôt"},
	"TOOL_MARK_ALL_NOTIFICATIONS_READ_USER_TITLE":                  {es: "Marcar todas las notificaciones como leídas", fr: "Marquer toutes les notifications comme lues"},
	"TOOL_MERGE_PULL_REQUEST_USER_TITLE":                           {es: "Fusionar un pull request", fr: "Fusionner une pull request"},
	"TOOL_PROJECTS_GET_USER_TITLE":                                 {es: "Obtener detalles de recursos de GitHub Projects", fr: "Obtenir les détails des ressources GitHub Projects"},
	"TOOL_PROJECTS_LIST_USER_TITLE":                                {es: "Listar recursos de GitHub Projects", fr: "Lister les ressources GitHub Projects"},
	"TOOL_PROJECTS_WRITE_USER_TITLE":                               {es: "Administrar GitHub Projects", fr: "Gérer GitHub Projects"},
	"TOOL_PULL_REQUEST_ARTIFACT_READ_USER_TITLE":                   {es: "Leer artefactos de pull requests", fr: "Lire les artefacts de pull request"},
	"TOOL_PULL_REQUEST_ARTIFACT_WRITE_USER_TITLE":                  {es: "Escribir artefactos de pull requests", fr: "Écrire des artefacts de pull request"},
	"TOOL_PULL_REQUEST_REVIEW_WRITE_USER_TITLE":                    {es: "Operaciones de escritura en revisiones de pull requests (crear, enviar, eliminar)", fr: "Opérations d’écriture sur les révisions de pull request (créer, envoyer, supprimer)"},
	"TOOL_PUSH_FILES_USER_TITLE":                                   {es: "Enviar archivos al repositorio", fr: "Envoyer des fichiers vers le dépôt"},
	"TOOL_REMOVE_ISSUE_COMMENT_REACTION_USER_TITLE":                {es: "Quitar una reacción al comentario de un issue o pull request", fr: "Supprimer une réaction au commentaire d’un issue ou d’une pull request"},
	"TOOL_REMOVE_ISSUE_REACTION_USER_TITLE":                        {es: "Quitar una reacción de un issue o pull request", fr: "Supprimer une réaction d’un issue ou d’une pull request"},
	"TOOL_REMOVE_PULL_REQUEST_REVIEW_COMMENT_REACTION_USER_TITLE":  {es: "Quitar una reacción al comentario de revisión del pull request", fr: "Supprimer une réaction au commentaire de révision de la pull request"},
	"TOOL_REMOVE_SUB_ISSUE_USER_TITLE":                             {es: "Quitar un sub-issue", fr: "Supprimer un sous-issue"},
	"TOOL_REPOSITORY_RULESET_READ_USER_TITLE":                      {es: "Leer conjuntos de reglas del repositorio", fr: "Lire les ensembles de règles du dépôt"},
	"TOOL_REPRIORITIZE_SUB_ISSUE_USER_TITLE":                       {es: "Cambiar la prioridad de un sub-issue", fr: "Modifier la priorité d’un sous-issue"},
	"TOOL_REQUEST_COPILOT_REVIEW_USER_TITLE":                       {es: "Solicitar una revisión de Copilot", fr: "Demander une révision Copilot"},
	"TOOL_REQUEST_PULL_REQUEST_REVIEWERS_USER_TITLE":               {es: "Solicitar revisores para el pull request", fr: "Demander des réviseurs pour la pull request"},
	"TOOL_RESOLVE_REVIEW_THREAD_USER_TITLE":                        {es: "Resolver un hilo de revisión", fr: "Résoudre un fil de révision"},
	"TOOL_SEARCH_CODE_USER_TITLE":                                  {es: "Buscar código", fr: "Rechercher du code"},
	"TOOL_SEARCH_COMMITS_USER_TITLE":                               {es: "Buscar commits", fr: "Rechercher des commits"},
	"TOOL_SEARCH_ISSUES_USER_TITLE":                                {es: "Buscar issues", fr: "Rechercher des issues"},
	"TOOL_SEARCH_ORGS_USER_TITLE":                                  {es: "Buscar organizaciones", fr: "Rechercher des organisations"},
	"TOOL_SEARCH_PULL_REQUESTS_USER_TITLE":                         {es: "Buscar pull requests", fr: "Rechercher des pull requests"},
	"TOOL_SEARCH_REPOSITORIES_USER_TITLE":                          {es: "Buscar repositorios", fr: "Rechercher des dépôts"},
	"TOOL_SEARCH_USERS_USER_TITLE":                                 {es: "Buscar usuarios", fr: "Rechercher des utilisateurs"},
	"TOOL_SET_ISSUE_FIELDS_USER_TITLE":                             {es: "Establecer campos del issue", fr: "Définir les champs de l’issue"},
	"TOOL_STAR_REPOSITORY_USER_TITLE":                              {es: "Destacar un repositorio", fr: "Ajouter un dépôt aux favoris"},
	"TOOL_SUBMIT_PENDING_PULL_REQUEST_REVIEW_USER_TITLE":           {es: "Enviar la revisión pendiente del pull request", fr: "Envoyer la révision en attente de la pull request"},
	"TOOL_SUB_ISSUE_WRITE_USER_TITLE":                              {es: "Cambiar un sub-issue", fr: "Modifier un sous-issue"},
	"TOOL_UI_GET_USER_TITLE":                                       {es: "Obtener datos de la interfaz", fr: "Obtenir les données de l’interface"},
	"TOOL_UNHIDE_ISSUE_COMMENT_USER_TITLE":                         {es: "Mostrar un comentario de issue", fr: "Afficher un commentaire d’issue"},
	"TOOL_UNHIDE_PULL_REQUEST_REVIEW_COMMENT_USER_TITLE":           {es: "Mostrar un comentario de revisión del pull request", fr: "Afficher un commentaire de révision de pull request"},
	"TOOL_UNHIDE_PULL_REQUEST_REVIEW_USER_TITLE":                   {es: "Mostrar una revisión del pull request", fr: "Afficher une révision de pull request"},
	"TOOL_UNRESOLVE_REVIEW_THREAD_USER_TITLE":                      {es: "Reabrir un hilo de revisión", fr: "Rouvrir un fil de révision"},
	"TOOL_UNSTAR_REPOSITORY_USER_TITLE":                            {es: "Quitar un repositorio de destacados", fr: "Retirer un dépôt des favoris"},
	"TOOL_UPDATE_CODE_SCANNING_ALERT_USER_TITLE":                   {es: "Actualizar una alerta de análisis de código", fr: "Mettre à jour une alerte d’analyse du code"},
	"TOOL_UPDATE_DEPENDABOT_ALERT_USER_TITLE":                      {es: "Actualizar una alerta de Dependabot", fr: "Mettre à jour une alerte Dependabot"},
	"TOOL_UPDATE_ISSUE_ASSIGNEES_USER_TITLE":                       {es: "Actualizar los responsables del issue", fr: "Mettre à jour les personnes assignées à l’issue"},
	"TOOL_UPDATE_ISSUE_BODY_USER_TITLE":                            {es: "Actualizar el cuerpo del issue", fr: "Mettre à jour le corps de l’issue"},
	"TOOL_UPDATE_ISSUE_COMMENT_USER_TITLE":                         {es: "Actualizar un comentario del issue", fr: "Mettre à jour un commentaire de l’issue"},
	"TOOL_UPDATE_ISSUE_LABELS_USER_TITLE":                          {es: "Actualizar las etiquetas del issue", fr: "Mettre à jour les labels de l’issue"},
	"TOOL_UPDATE_ISSUE_MILESTONE_USER_TITLE":                       {es: "Actualizar el hito del issue", fr: "Mettre à jour le jalon de l’issue"},
	"TOOL_UPDATE_ISSUE_STATE_USER_TITLE":                           {es: "Actualizar el estado del issue", fr: "Mettre à jour l’état de l’issue"},
	"TOOL_UPDATE_ISSUE_STATUS_USER_TITLE":                          {es: "Actualizar el estado del issue", fr: "Mettre à jour le statut de l’issue"},
	"TOOL_UPDATE_ISSUE_TITLE_USER_TITLE":                           {es: "Actualizar el título del issue", fr: "Mettre à jour le titre de l’issue"},
	"TOOL_UPDATE_ISSUE_TYPE_USER_TITLE":                            {es: "Actualizar el tipo de issue", fr: "Mettre à jour le type d’issue"},
	"TOOL_UPDATE_PULL_REQUEST_BODY_USER_TITLE":                     {es: "Actualizar el cuerpo del pull request", fr: "Mettre à jour le corps de la pull request"},
	"TOOL_UPDATE_PULL_REQUEST_BRANCH_USER_TITLE":                   {es: "Actualizar la rama del pull request", fr: "Mettre à jour la branche de la pull request"},
	"TOOL_UPDATE_PULL_REQUEST_DRAFT_STATE_USER_TITLE":              {es: "Actualizar el estado de borrador del pull request", fr: "Mettre à jour l’état brouillon de la pull request"},
	"TOOL_UPDATE_PULL_REQUEST_STATE_USER_TITLE":                    {es: "Actualizar el estado del pull request", fr: "Mettre à jour l’état de la pull request"},
	"TOOL_UPDATE_PULL_REQUEST_TITLE_USER_TITLE":                    {es: "Actualizar el título del pull request", fr: "Mettre à jour le titre de la pull request"},
	"TOOL_UPDATE_PULL_REQUEST_USER_TITLE":                          {es: "Editar un pull request", fr: "Modifier une pull request"},
	"TOOL_UPDATE_SECRET_SCANNING_ALERT_USER_TITLE":                 {es: "Actualizar una alerta de análisis de secretos", fr: "Mettre à jour une alerte de détection de secrets"},
	"TOOL_ADD_AUTOMATION_TO_GROUP_USER_TITLE":                      {es: "Añadir una automatización al grupo", fr: "Ajouter une automatisation au groupe"},
	"TOOL_CREATE_AUTOMATION_USER_TITLE":                            {es: "Crear una automatización del repositorio", fr: "Créer une automatisation du dépôt"},
	"TOOL_CREATE_AUTOMATION_GROUP_USER_TITLE":                      {es: "Crear un grupo de automatización", fr: "Créer un groupe d’automatisation"},
	"TOOL_DELETE_AUTOMATION_USER_TITLE":                            {es: "Eliminar una automatización del repositorio", fr: "Supprimer une automatisation du dépôt"},
	"TOOL_GET_AUTOMATION_USER_TITLE":                               {es: "Obtener una automatización del repositorio", fr: "Obtenir une automatisation du dépôt"},
	"TOOL_GET_AUTOMATION_GROUP_USER_TITLE":                         {es: "Obtener un grupo de automatización", fr: "Obtenir un groupe d’automatisation"},
	"TOOL_GET_AUTOMATION_REVISION_USER_TITLE":                      {es: "Obtener una revisión de automatización", fr: "Obtenir une révision d’automatisation"},
	"TOOL_GET_AUTOMATIONS_CONFIGURATION_FOR_REPOSITORY_USER_TITLE": {es: "Obtener la configuración de automatización del repositorio", fr: "Obtenir la configuration d’automatisation du dépôt"},
	"TOOL_GET_COPILOT_TASK_STATUS_USER_TITLE":                      {es: "Obtener el estado de la tarea de Copilot", fr: "Obtenir le statut de la tâche Copilot"},
	"TOOL_LIST_AUTOMATION_GROUPS_USER_TITLE":                       {es: "Listar grupos de automatización", fr: "Lister les groupes d’automatisation"},
	"TOOL_LIST_AUTOMATION_REVISIONS_USER_TITLE":                    {es: "Listar revisiones de automatización", fr: "Lister les révisions d’automatisation"},
	"TOOL_LIST_AUTOMATIONS_USER_TITLE":                             {es: "Listar automatizaciones del repositorio", fr: "Lister les automatisations du dépôt"},
	"TOOL_LIST_AVAILABLE_AUTOMATION_TOOLS_USER_TITLE":              {es: "Listar herramientas de automatización disponibles", fr: "Lister les outils d’automatisation disponibles"},
	"TOOL_LIST_AVAILABLE_AUTOMATION_TRIGGERS_USER_TITLE":           {es: "Listar activadores de automatización disponibles", fr: "Lister les déclencheurs d’automatisation disponibles"},
	"TOOL_REMOVE_AUTOMATION_FROM_GROUP_USER_TITLE":                 {es: "Quitar una automatización del grupo", fr: "Retirer une automatisation du groupe"},
	"TOOL_RUN_AUTOMATION_USER_TITLE":                               {es: "Ejecutar una automatización del repositorio", fr: "Exécuter une automatisation du dépôt"},
	"TOOL_UPDATE_AUTOMATION_USER_TITLE":                            {es: "Actualizar una automatización del repositorio", fr: "Mettre à jour une automatisation du dépôt"},
}

// WithToolTitleLanguage applies a static language pack to user-facing tool
// titles when enabled. The base translator remains responsible for per-key
// overrides.
func WithToolTitleLanguage(t TranslationHelperFunc, language string, enabled bool) TranslationHelperFunc {
	if !enabled {
		return t
	}

	language = strings.ToLower(strings.TrimSpace(language))
	if language != "es" && language != "fr" {
		return t
	}

	return func(key, defaultValue string) string {
		normalizedKey := strings.ToUpper(key)
		if !strings.HasSuffix(normalizedKey, "_USER_TITLE") {
			return t(key, defaultValue)
		}

		title, ok := localizedToolTitles[normalizedKey]
		if ok {
			if language == "es" && title.es != "" {
				defaultValue = title.es
			} else if language == "fr" && title.fr != "" {
				defaultValue = title.fr
			}
		}
		return t(key, defaultValue)
	}
}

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
	ToolTitleKeyActionsGet:                               {es: "Obtener detalles de recursos de GitHub Actions (flujos de trabajo, ejecuciones, trabajos y artefactos)", fr: "Obtenir des détails sur les ressources GitHub Actions (workflows, exécutions, tâches et artefacts)"},
	ToolTitleKeyActionsList:                              {es: "Listar los flujos de trabajo de GitHub Actions de un repositorio", fr: "Lister les workflows GitHub Actions d’un dépôt"},
	ToolTitleKeyActionsRunTrigger:                        {es: "Activar acciones de flujos de trabajo de GitHub Actions", fr: "Déclencher des actions de workflow GitHub Actions"},
	ToolTitleKeyAddCommentToPendingReview:                {es: "Añadir un comentario a la revisión pendiente más reciente del pull request", fr: "Ajouter un commentaire à la dernière révision en attente de la pull request"},
	ToolTitleKeyAddIssueCommentReaction:                  {es: "Añadir una reacción al comentario de un issue o pull request", fr: "Ajouter une réaction au commentaire d’un issue ou d’une pull request"},
	ToolTitleKeyAddIssueComment:                          {es: "Añadir un comentario a un issue o pull request", fr: "Ajouter un commentaire à un issue ou une pull request"},
	ToolTitleKeyAddIssueReaction:                         {es: "Añadir una reacción a un issue o pull request", fr: "Ajouter une réaction à un issue ou une pull request"},
	ToolTitleKeyAddPullRequestReviewCommentReaction:      {es: "Añadir una reacción al comentario de revisión del pull request", fr: "Ajouter une réaction au commentaire de révision de la pull request"},
	ToolTitleKeyAddPullRequestReviewComment:              {es: "Añadir un comentario de revisión al pull request", fr: "Ajouter un commentaire de révision à la pull request"},
	ToolTitleKeyAddReplyToPullRequestComment:             {es: "Responder a un comentario del pull request", fr: "Répondre à un commentaire de pull request"},
	ToolTitleKeyAddSubIssue:                              {es: "Añadir un sub-issue", fr: "Ajouter un sous-issue"},
	ToolTitleKeyAssignCopilotToIssue:                     {es: "Asignar Copilot a un issue", fr: "Assigner Copilot à un issue"},
	ToolTitleKeyAssignCopilotToIssueWithIntent:           {es: "Asignar Copilot a un issue con instrucciones", fr: "Assigner Copilot à un issue avec une intention"},
	ToolTitleKeyCreateBranch:                             {es: "Crear una rama", fr: "Créer une branche"},
	ToolTitleKeyCreateIssue:                              {es: "Crear un issue", fr: "Créer un issue"},
	ToolTitleKeyCreateOrUpdateFile:                       {es: "Crear o actualizar un archivo", fr: "Créer ou mettre à jour un fichier"},
	ToolTitleKeyCreatePullRequestReview:                  {es: "Crear una revisión del pull request", fr: "Créer une révision de pull request"},
	ToolTitleKeyCreatePullRequest:                        {es: "Abrir un nuevo pull request", fr: "Ouvrir une nouvelle pull request"},
	ToolTitleKeyCreateRepositoryRuleset:                  {es: "Crear un conjunto de reglas del repositorio", fr: "Créer un ensemble de règles du dépôt"},
	ToolTitleKeyCreateRepository:                         {es: "Crear un repositorio", fr: "Créer un dépôt"},
	ToolTitleKeyCustomPropertiesRead:                     {es: "Leer propiedades personalizadas", fr: "Lire les propriétés personnalisées"},
	ToolTitleKeyCustomPropertiesWrite:                    {es: "Establecer propiedades personalizadas", fr: "Définir les propriétés personnalisées"},
	ToolTitleKeyDeleteFile:                               {es: "Eliminar un archivo", fr: "Supprimer un fichier"},
	ToolTitleKeyDeletePendingPullRequestReview:           {es: "Eliminar la revisión pendiente del pull request", fr: "Supprimer la révision en attente de la pull request"},
	ToolTitleKeyDeleteRepository:                         {es: "Eliminar un repositorio", fr: "Supprimer un dépôt"},
	ToolTitleKeyDiscussionCommentWrite:                   {es: "Administrar comentarios de debates", fr: "Gérer les commentaires de discussion"},
	ToolTitleKeyDismissNotification:                      {es: "Descartar una notificación", fr: "Ignorer une notification"},
	ToolTitleKeyEnablePullRequestAutoMerge:               {es: "Habilitar la fusión automática del pull request", fr: "Activer la fusion automatique de la pull request"},
	ToolTitleKeyFindDuplicate:                            {es: "Buscar issues duplicados", fr: "Rechercher des issues en double"},
	ToolTitleKeyForkRepository:                           {es: "Crear un fork del repositorio", fr: "Créer un fork du dépôt"},
	ToolTitleKeyGetCodeQualityFinding:                    {es: "Obtener un hallazgo de calidad del código", fr: "Obtenir une anomalie de qualité du code"},
	ToolTitleKeyGetCodeScanningAlert:                     {es: "Obtener una alerta de análisis de código", fr: "Obtenir une alerte d’analyse du code"},
	ToolTitleKeyGetCommits:                               {es: "Obtener detalles de los commits", fr: "Obtenir les détails des commits"},
	ToolTitleKeyGetDependabotAlert:                       {es: "Obtener una alerta de Dependabot", fr: "Obtenir une alerte Dependabot"},
	ToolTitleKeyGetDiscussionComments:                    {es: "Obtener comentarios del debate", fr: "Obtenir les commentaires de discussion"},
	ToolTitleKeyGetDiscussion:                            {es: "Obtener un debate", fr: "Obtenir une discussion"},
	ToolTitleKeyGetFileBlame:                             {es: "Obtener información de atribución del archivo", fr: "Obtenir les informations de traçabilité du fichier"},
	ToolTitleKeyGetFileContents:                          {es: "Obtener el contenido de un archivo o directorio", fr: "Obtenir le contenu d’un fichier ou d’un répertoire"},
	ToolTitleKeyGetGlobalSecurityAdvisory:                {es: "Obtener un aviso de seguridad global", fr: "Obtenir un avis de sécurité global"},
	ToolTitleKeyGetJobLogsConsolidated:                   {es: "Obtener registros de trabajos de flujos de trabajo de GitHub Actions", fr: "Obtenir les journaux des tâches de workflow GitHub Actions"},
	ToolTitleKeyGetLatestRelease:                         {es: "Obtener la versión más reciente", fr: "Obtenir la dernière version"},
	ToolTitleKeyGetMe:                                    {es: "Obtener mi perfil de usuario", fr: "Obtenir mon profil utilisateur"},
	ToolTitleKeyGetNotificationDetails:                   {es: "Obtener detalles de la notificación", fr: "Obtenir les détails de la notification"},
	ToolTitleKeyGetPullRequest:                           {es: "Obtener detalles de un pull request", fr: "Obtenir les détails d’une pull request"},
	ToolTitleKeyGetReleaseByTag:                          {es: "Obtener una versión por nombre de etiqueta", fr: "Obtenir une version par nom de tag"},
	ToolTitleKeyGetRepositoryTree:                        {es: "Obtener el árbol del repositorio", fr: "Obtenir l’arborescence du dépôt"},
	ToolTitleKeyGetSecretScanningAlert:                   {es: "Obtener una alerta de análisis de secretos", fr: "Obtenir une alerte de détection de secrets"},
	ToolTitleKeyGetTag:                                   {es: "Obtener detalles de la etiqueta", fr: "Obtenir les détails du tag"},
	ToolTitleKeyHideIssueComment:                         {es: "Ocultar un comentario de issue", fr: "Masquer un commentaire d’issue"},
	ToolTitleKeyHidePullRequestReviewComment:             {es: "Ocultar un comentario de revisión del pull request", fr: "Masquer un commentaire de révision de pull request"},
	ToolTitleKeyHidePullRequestReview:                    {es: "Ocultar una revisión del pull request", fr: "Masquer une révision de pull request"},
	ToolTitleKeyIssueArtifactRead:                        {es: "Leer artefactos de issues", fr: "Lire les artefacts d’issue"},
	ToolTitleKeyIssueArtifactWrite:                       {es: "Escribir artefactos de issues", fr: "Écrire des artefacts d’issue"},
	ToolTitleKeyIssueDependencyRead:                      {es: "Leer dependencias de issues", fr: "Lire les dépendances d’issue"},
	ToolTitleKeyIssueDependencyWrite:                     {es: "Cambiar dependencias de issues", fr: "Modifier les dépendances d’issue"},
	ToolTitleKeyIssueRead:                                {es: "Obtener detalles del issue", fr: "Obtenir les détails de l’issue"},
	ToolTitleKeyIssueWrite:                               {es: "Crear o actualizar un issue o pull request", fr: "Créer ou mettre à jour un issue ou une pull request"},
	ToolTitleKeyListBranches:                             {es: "Listar ramas", fr: "Lister les branches"},
	ToolTitleKeyListCodeQualityFindings:                  {es: "Listar hallazgos de calidad del código", fr: "Lister les anomalies de qualité du code"},
	ToolTitleKeyListCodeScanningAlerts:                   {es: "Listar alertas de análisis de código", fr: "Lister les alertes d’analyse du code"},
	ToolTitleKeyListCommits:                              {es: "Listar commits", fr: "Lister les commits"},
	ToolTitleKeyListDependabotAlerts:                     {es: "Listar alertas de Dependabot", fr: "Lister les alertes Dependabot"},
	ToolTitleKeyListDiscussions:                          {es: "Listar debates", fr: "Lister les discussions"},
	ToolTitleKeyListDiscussionCategories:                 {es: "Listar categorías de debate", fr: "Lister les catégories de discussion"},
	ToolTitleKeyListGlobalSecurityAdvisories:             {es: "Listar avisos de seguridad globales", fr: "Lister les avis de sécurité globaux"},
	ToolTitleKeyListIssues:                               {es: "Listar issues", fr: "Lister les issues"},
	ToolTitleKeyListIssueFields:                          {es: "Listar campos de issues", fr: "Lister les champs d’issue"},
	ToolTitleKeyListIssueTypes:                           {es: "Listar tipos de issue disponibles", fr: "Lister les types d’issue disponibles"},
	ToolTitleKeyListNotifications:                        {es: "Listar notificaciones", fr: "Lister les notifications"},
	ToolTitleKeyListOrgRepositorySecurityAdvisories:      {es: "Listar avisos de seguridad de repositorios de la organización", fr: "Lister les avis de sécurité des dépôts de l’organisation"},
	ToolTitleKeyListPullRequests:                         {es: "Listar pull requests", fr: "Lister les pull requests"},
	ToolTitleKeyListReleases:                             {es: "Listar versiones", fr: "Lister les versions"},
	ToolTitleKeyListRepositoryCollaborators:              {es: "Listar colaboradores del repositorio", fr: "Lister les collaborateurs du dépôt"},
	ToolTitleKeyListRepositorySecurityAdvisories:         {es: "Listar avisos de seguridad del repositorio", fr: "Lister les avis de sécurité du dépôt"},
	ToolTitleKeyListSecretScanningAlerts:                 {es: "Listar alertas de análisis de secretos", fr: "Lister les alertes de détection de secrets"},
	ToolTitleKeyListStarredRepositories:                  {es: "Listar repositorios destacados", fr: "Lister les dépôts favoris"},
	ToolTitleKeyListTags:                                 {es: "Listar etiquetas", fr: "Lister les tags"},
	ToolTitleKeyManageNotificationSubscription:           {es: "Administrar suscripciones de notificaciones", fr: "Gérer les abonnements aux notifications"},
	ToolTitleKeyManageRepositoryNotificationSubscription: {es: "Administrar la suscripción a notificaciones del repositorio", fr: "Gérer l’abonnement aux notifications du dépôt"},
	ToolTitleKeyMarkAllNotificationsRead:                 {es: "Marcar todas las notificaciones como leídas", fr: "Marquer toutes les notifications comme lues"},
	ToolTitleKeyMergePullRequest:                         {es: "Fusionar un pull request", fr: "Fusionner une pull request"},
	ToolTitleKeyProjectsGet:                              {es: "Obtener detalles de recursos de GitHub Projects", fr: "Obtenir les détails des ressources GitHub Projects"},
	ToolTitleKeyProjectsList:                             {es: "Listar recursos de GitHub Projects", fr: "Lister les ressources GitHub Projects"},
	ToolTitleKeyProjectsWrite:                            {es: "Administrar GitHub Projects", fr: "Gérer GitHub Projects"},
	ToolTitleKeyPullRequestArtifactRead:                  {es: "Leer artefactos de pull requests", fr: "Lire les artefacts de pull request"},
	ToolTitleKeyPullRequestArtifactWrite:                 {es: "Escribir artefactos de pull requests", fr: "Écrire des artefacts de pull request"},
	ToolTitleKeyPullRequestReviewWrite:                   {es: "Operaciones de escritura en revisiones de pull requests (crear, enviar, eliminar)", fr: "Opérations d’écriture sur les révisions de pull request (créer, envoyer, supprimer)"},
	ToolTitleKeyPushFiles:                                {es: "Enviar archivos al repositorio", fr: "Envoyer des fichiers vers le dépôt"},
	ToolTitleKeyRemoveIssueCommentReaction:               {es: "Quitar una reacción al comentario de un issue o pull request", fr: "Supprimer une réaction au commentaire d’un issue ou d’une pull request"},
	ToolTitleKeyRemoveIssueReaction:                      {es: "Quitar una reacción de un issue o pull request", fr: "Supprimer une réaction d’un issue ou d’une pull request"},
	ToolTitleKeyRemovePullRequestReviewCommentReaction:   {es: "Quitar una reacción al comentario de revisión del pull request", fr: "Supprimer une réaction au commentaire de révision de la pull request"},
	ToolTitleKeyRemoveSubIssue:                           {es: "Quitar un sub-issue", fr: "Supprimer un sous-issue"},
	ToolTitleKeyRepositoryRulesetRead:                    {es: "Leer conjuntos de reglas del repositorio", fr: "Lire les ensembles de règles du dépôt"},
	ToolTitleKeyReprioritizeSubIssue:                     {es: "Cambiar la prioridad de un sub-issue", fr: "Modifier la priorité d’un sous-issue"},
	ToolTitleKeyRequestCopilotReview:                     {es: "Solicitar una revisión de Copilot", fr: "Demander une révision Copilot"},
	ToolTitleKeyRequestPullRequestReviewers:              {es: "Solicitar revisores para el pull request", fr: "Demander des réviseurs pour la pull request"},
	ToolTitleKeyResolveReviewThread:                      {es: "Resolver un hilo de revisión", fr: "Résoudre un fil de révision"},
	ToolTitleKeySearchCode:                               {es: "Buscar código", fr: "Rechercher du code"},
	ToolTitleKeySearchCommits:                            {es: "Buscar commits", fr: "Rechercher des commits"},
	ToolTitleKeySearchIssues:                             {es: "Buscar issues", fr: "Rechercher des issues"},
	ToolTitleKeySearchOrgs:                               {es: "Buscar organizaciones", fr: "Rechercher des organisations"},
	ToolTitleKeySearchPullRequests:                       {es: "Buscar pull requests", fr: "Rechercher des pull requests"},
	ToolTitleKeySearchRepositories:                       {es: "Buscar repositorios", fr: "Rechercher des dépôts"},
	ToolTitleKeySearchUsers:                              {es: "Buscar usuarios", fr: "Rechercher des utilisateurs"},
	ToolTitleKeySetIssueFields:                           {es: "Establecer campos del issue", fr: "Définir les champs de l’issue"},
	ToolTitleKeyStarRepository:                           {es: "Destacar un repositorio", fr: "Ajouter un dépôt aux favoris"},
	ToolTitleKeySubmitPendingPullRequestReview:           {es: "Enviar la revisión pendiente del pull request", fr: "Envoyer la révision en attente de la pull request"},
	ToolTitleKeySubIssueWrite:                            {es: "Cambiar un sub-issue", fr: "Modifier un sous-issue"},
	ToolTitleKeyUIGet:                                    {es: "Obtener datos de la interfaz", fr: "Obtenir les données de l’interface"},
	ToolTitleKeyUnhideIssueComment:                       {es: "Mostrar un comentario de issue", fr: "Afficher un commentaire d’issue"},
	ToolTitleKeyUnhidePullRequestReviewComment:           {es: "Mostrar un comentario de revisión del pull request", fr: "Afficher un commentaire de révision de pull request"},
	ToolTitleKeyUnhidePullRequestReview:                  {es: "Mostrar una revisión del pull request", fr: "Afficher une révision de pull request"},
	ToolTitleKeyUnresolveReviewThread:                    {es: "Reabrir un hilo de revisión", fr: "Rouvrir un fil de révision"},
	ToolTitleKeyUnstarRepository:                         {es: "Quitar un repositorio de destacados", fr: "Retirer un dépôt des favoris"},
	ToolTitleKeyUpdateCodeScanningAlert:                  {es: "Actualizar una alerta de análisis de código", fr: "Mettre à jour une alerte d’analyse du code"},
	ToolTitleKeyUpdateDependabotAlert:                    {es: "Actualizar una alerta de Dependabot", fr: "Mettre à jour une alerte Dependabot"},
	ToolTitleKeyUpdateIssueAssignees:                     {es: "Actualizar los responsables del issue", fr: "Mettre à jour les personnes assignées à l’issue"},
	ToolTitleKeyUpdateIssueBody:                          {es: "Actualizar el cuerpo del issue", fr: "Mettre à jour le corps de l’issue"},
	ToolTitleKeyUpdateIssueComment:                       {es: "Actualizar un comentario del issue", fr: "Mettre à jour un commentaire de l’issue"},
	ToolTitleKeyUpdateIssueLabels:                        {es: "Actualizar las etiquetas del issue", fr: "Mettre à jour les labels de l’issue"},
	ToolTitleKeyUpdateIssueMilestone:                     {es: "Actualizar el hito del issue", fr: "Mettre à jour le jalon de l’issue"},
	ToolTitleKeyUpdateIssueState:                         {es: "Actualizar el estado del issue", fr: "Mettre à jour l’état de l’issue"},
	ToolTitleKeyUpdateIssueStatus:                        {es: "Actualizar el estado del issue", fr: "Mettre à jour le statut de l’issue"},
	ToolTitleKeyUpdateIssueTitle:                         {es: "Actualizar el título del issue", fr: "Mettre à jour le titre de l’issue"},
	ToolTitleKeyUpdateIssueType:                          {es: "Actualizar el tipo de issue", fr: "Mettre à jour le type d’issue"},
	ToolTitleKeyUpdatePullRequestBody:                    {es: "Actualizar el cuerpo del pull request", fr: "Mettre à jour le corps de la pull request"},
	ToolTitleKeyUpdatePullRequestBranch:                  {es: "Actualizar la rama del pull request", fr: "Mettre à jour la branche de la pull request"},
	ToolTitleKeyUpdatePullRequestDraftState:              {es: "Actualizar el estado de borrador del pull request", fr: "Mettre à jour l’état brouillon de la pull request"},
	ToolTitleKeyUpdatePullRequestState:                   {es: "Actualizar el estado del pull request", fr: "Mettre à jour l’état de la pull request"},
	ToolTitleKeyUpdatePullRequestTitle:                   {es: "Actualizar el título del pull request", fr: "Mettre à jour le titre de la pull request"},
	ToolTitleKeyUpdatePullRequest:                        {es: "Editar un pull request", fr: "Modifier une pull request"},
	ToolTitleKeyUpdateSecretScanningAlert:                {es: "Actualizar una alerta de análisis de secretos", fr: "Mettre à jour une alerte de détection de secrets"},
	ToolTitleKeyAddAutomationToGroup:                     {es: "Añadir una automatización al grupo", fr: "Ajouter une automatisation au groupe"},
	ToolTitleKeyCreateAutomation:                         {es: "Crear una automatización del repositorio", fr: "Créer une automatisation du dépôt"},
	ToolTitleKeyCreateAutomationGroup:                    {es: "Crear un grupo de automatización", fr: "Créer un groupe d’automatisation"},
	ToolTitleKeyDeleteAutomation:                         {es: "Eliminar una automatización del repositorio", fr: "Supprimer une automatisation du dépôt"},
	ToolTitleKeyGetAutomation:                            {es: "Obtener una automatización del repositorio", fr: "Obtenir une automatisation du dépôt"},
	ToolTitleKeyGetAutomationGroup:                       {es: "Obtener un grupo de automatización", fr: "Obtenir un groupe d’automatisation"},
	ToolTitleKeyGetAutomationRevision:                    {es: "Obtener una revisión de automatización", fr: "Obtenir une révision d’automatisation"},
	ToolTitleKeyGetAutomationsConfigurationForRepository: {es: "Obtener la configuración de automatización del repositorio", fr: "Obtenir la configuration d’automatisation du dépôt"},
	ToolTitleKeyGetCopilotTaskStatus:                     {es: "Obtener el estado de la tarea de Copilot", fr: "Obtenir le statut de la tâche Copilot"},
	ToolTitleKeyListAutomationGroups:                     {es: "Listar grupos de automatización", fr: "Lister les groupes d’automatisation"},
	ToolTitleKeyListAutomationRevisions:                  {es: "Listar revisiones de automatización", fr: "Lister les révisions d’automatisation"},
	ToolTitleKeyListAutomations:                          {es: "Listar automatizaciones del repositorio", fr: "Lister les automatisations du dépôt"},
	ToolTitleKeyListAvailableAutomationTools:             {es: "Listar herramientas de automatización disponibles", fr: "Lister les outils d’automatisation disponibles"},
	ToolTitleKeyListAvailableAutomationTriggers:          {es: "Listar activadores de automatización disponibles", fr: "Lister les déclencheurs d’automatisation disponibles"},
	ToolTitleKeyRemoveAutomationFromGroup:                {es: "Quitar una automatización del grupo", fr: "Retirer une automatisation du groupe"},
	ToolTitleKeyRunAutomation:                            {es: "Ejecutar una automatización del repositorio", fr: "Exécuter une automatisation du dépôt"},
	ToolTitleKeyUpdateAutomation:                         {es: "Actualizar una automatización del repositorio", fr: "Mettre à jour une automatisation du dépôt"},
}

// WithToolTitleLanguage applies a static language pack to user-facing tool
// titles when enabled. The base translator remains responsible for per-key
// overrides.
func WithToolTitleLanguage(t TranslationHelperFunc, language string, enabled bool) TranslationHelperFunc {
	language = DefaultToolTitleLanguage(language, enabled)
	if language == "en" {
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

// DefaultToolTitleLanguage resolves the configured language pack or English
// when no supported static pack is enabled.
func DefaultToolTitleLanguage(language string, enabled bool) string {
	language = strings.ToLower(strings.TrimSpace(language))
	if enabled && (language == "es" || language == "fr") {
		return language
	}
	return "en"
}

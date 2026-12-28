package container

import "deltaagent.app/delta-agent/internal/i18n"

// Devcontainer and feature notes are worded for the panel: the English is
// what doctor and `delta-agent container` print, and each note carries its
// message beside it. Values inside a note (names, service names, feature ids
// and the devcontainer's own reasons) are arguments, and a list joins them
// through one of the separator messages.
var (
	msgNoteList = i18n.Define("server.devcontainer.note.list", "{first}, {rest}",
		"Joins a list of names in a devcontainer or feature note.")
	msgNoteOr = i18n.Define("server.devcontainer.note.or", "{first} or {rest}",
		"Joins two names in a devcontainer note: agents run as your own user id, not remoteUser or containerUser.")

	msgNoteOmittedBuildArgs = i18n.Define("server.devcontainer.note.omittedBuildArgs",
		"build arguments that use variables are left out: {names}",
		"A note on a devcontainer: the build arguments whose value uses a variable are skipped. {names} is a list of build argument names.")
	msgNoteOmittedEnv = i18n.Define("server.devcontainer.note.omittedEnv",
		"variables Delta Agent cannot set in the image are left out (only {syntax} is substituted): {names}",
		"A note on a devcontainer: environment variables whose value Delta Agent cannot write into the image are skipped. {syntax} is the literal text ${containerEnv:NAME}; {names} is a list of variable names.")
	msgNoteLifecycle = i18n.Define("server.devcontainer.note.lifecycle",
		"lifecycle commands do not run in task containers: {commands}",
		"A note on a devcontainer: its lifecycle commands (such as postCreateCommand) are not run. {commands} is a list of their names.")
	msgNoteRunOptions = i18n.Define("server.devcontainer.note.runOptions",
		"run options are ignored (Delta Agent decides how a task container runs): {names}",
		"A note on a devcontainer: options that decide how its container runs are ignored. {names} is a list of their names.")
	msgNoteUsers = i18n.Define("server.devcontainer.note.users",
		"agents run as your own user id, not {users}",
		"A note on a devcontainer: its remoteUser and containerUser are not used because task containers run as the operator's user. {users} is a list of those user names.")
	msgNoteBuildOptions = i18n.Define("server.devcontainer.note.buildOptions",
		"build.options are not passed to the build",
		"A note on a devcontainer: build.options is not passed to the image build. build.options is a devcontainer.json key: keep it.")
	msgNoteFeaturesOff = i18n.Define("server.devcontainer.note.featuresOff",
		"features set to false are not installed: {names}",
		"A note on a devcontainer: features marked false are not installed. {names} is a list of feature references.")

	msgUnsupportedManyDefinitions = i18n.Define("server.devcontainer.unsupported.manyDefinitions",
		"the repository has {count, plural, one {# definition} other {# definitions}} ({definitions}); Delta Agent cannot tell which to use, so name an image in the project's settings",
		"Why a project's devcontainer is not used: the repository has more than one definition. {count} is their number, {definitions} a list of their paths.")
	msgUnsupportedNoSource = i18n.Define("server.devcontainer.unsupported.noSource",
		"it names neither an image nor a Dockerfile",
		"Why a project's devcontainer is not used: the definition names no image and no Dockerfile.")
	msgUnsupportedComposeExtends = i18n.Define("server.devcontainer.unsupported.composeExtends",
		"its service {service} extends another service, which Delta Agent does not follow; name the image in the project's settings instead",
		"Why a project's devcontainer is not used: its Compose service extends another service. {service} is the service's name.")
	msgUnsupportedComposeInline = i18n.Define("server.devcontainer.unsupported.composeInline",
		"its service {service} builds from dockerfile_inline, which Delta Agent does not use; move the Dockerfile into a file",
		"Why a project's devcontainer is not used: its Compose service builds from dockerfile_inline. {service} is the service's name; dockerfile_inline is a Compose key: keep it.")
	msgUnsupportedComposeRemote = i18n.Define("server.devcontainer.unsupported.composeRemote",
		"its service {service} builds from a remote context ({context}), which Delta Agent does not fetch",
		"Why a project's devcontainer is not used: its Compose service builds from a remote build context. {service} is the service's name; {context} is a URL or repository.")
	msgNoteNotUsed = i18n.Define("server.devcontainer.note.notUsed",
		"the devcontainer is not used: {reason}",
		"A note on a project whose devcontainer Delta Agent cannot use. {reason} is the reason, worded by its own message.")

	msgNoteComposeBuildArgs = i18n.Define("server.devcontainer.note.composeBuildArgs",
		"build arguments of service {service} that need a value from the environment are left out: {names}",
		"A note on a devcontainer that uses Docker Compose: build arguments of its service that need an environment variable are skipped. {service} is the service's name, {names} a list of build argument names.")
	msgNoteComposeBuildOptions = i18n.Define("server.devcontainer.note.composeBuildOptions",
		"build options of service {service} are not used: {names}",
		"A note on a devcontainer that uses Docker Compose: build options of its service are not passed to the build. {service} is the service's name, {names} a list of build option names.")
	msgNoteComposeEnv = i18n.Define("server.devcontainer.note.composeEnv",
		"environment variables of service {service} that need a value Delta Agent cannot know are left out: {names}",
		"A note on a devcontainer that uses Docker Compose: environment variables of its service whose value needs a variable Delta Agent cannot know are skipped. {service} is the service's name, {names} a list of variable names.")
	msgNoteComposeRunOptions = i18n.Define("server.devcontainer.note.composeRunOptions",
		"run options of service {service} are ignored (Delta Agent decides how a task container runs): {names}",
		"A note on a devcontainer that uses Docker Compose: run options of its service are ignored. {service} is the service's name, {names} a list of option names.")
	msgNoteComposeOtherServices = i18n.Define("server.devcontainer.note.composeOtherServices",
		"the other compose services are not started: {names}",
		"A note on a devcontainer that uses Docker Compose: services other than its own are not started. {names} is a list of service names.")

	msgFeatureNoteAsks = i18n.Define("server.container.feature.note.asks",
		"feature {feature} asks for {asks}, which task containers are not given; what needs it may not work there",
		"A note on a built devcontainer feature: the feature asks for container options Delta Agent does not grant. {feature} is the feature id, {asks} a list of what it asks for (privileged, capAdd, mounts, entrypoint).")
	msgFeatureNoteLifecycle = i18n.Define("server.container.feature.note.lifecycle",
		"feature {feature}'s lifecycle commands do not run in task containers: {commands}",
		"A note on a built devcontainer feature: its lifecycle commands are not run. {feature} is the feature id, {commands} a list of command names.")
	msgFeatureNoteVariables = i18n.Define("server.container.feature.note.variables",
		"feature {feature} sets variables Delta Agent cannot write into the image: {variables}",
		"A note on a built devcontainer feature: its containerEnv variables cannot be written into the image. {feature} is the feature id, {variables} a list of variable names.")
)

// addNote appends m worded with args to d's notes and their panel messages.
func (d *Devcontainer) addNote(m i18n.Message, args i18n.Args) {
	text, msg := m.Say(args)
	d.Notes = append(d.Notes, text)
	d.NotesMsg = append(d.NotesMsg, msg)
}

// setUnsupported sets the reason no image can be made from d, with its
// panel message.
func (d *Devcontainer) setUnsupported(m i18n.Message, args i18n.Args) {
	d.Unsupported, d.UnsupportedMsg = m.Say(args)
}

// addNote appends m worded with args to rec's notes and their panel messages.
func (rec *FeatureRecord) addNote(m i18n.Message, args i18n.Args) {
	text, msg := m.Say(args)
	rec.Notes = append(rec.Notes, text)
	rec.NotesMsg = append(rec.NotesMsg, msg)
}

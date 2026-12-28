package echo

import "strings"

// protocolWords are field names and enumerated values of the model APIs and of
// JSON Schema, normalized. They are the provider's vocabulary: "'temperature'
// is not supported" stays readable even though the request has that field.
var protocolWords = func() map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.Fields(`
		model models messages message role roles content contents parts part text type types object name names id ids index
		system developer user assistant tool tools tool_choice tool_calls tool_call tool_call_id tool_use tool_use_id tool_result
		function functions function_call function_call_output function_response function_declarations call_id arguments args input
		inputs output outputs prompt instructions stream stream_options include_usage max_tokens max_completion_tokens
		max_output_tokens maxOutputTokens max_tool_calls temperature top_p top_k topP topK n stop stop_sequences stopSequences seed
		presence_penalty frequency_penalty logit_bias logprobs top_logprobs response_format responseFormat json_object json_schema
		schema strict reasoning reasoning_effort reasoning_content effort summary thinking thinking_config thinkingConfig
		budget_tokens thinkingBudget redacted_thinking signature encrypted_content enabled disabled adaptive low medium high xhigh
		max minimal none auto any required parallel_tool_calls store metadata user_id service_tier default flex priority batch
		truncation previous_response_id conversation include input_text output_text input_image input_audio input_file image image_url
		image_urls detail url source media media_type mime_type mimeType data base64 inline_data inlineData file file_data fileData
		file_id file_uri audio video document documents title context citations cache_control ephemeral ttl context_management
		output_config generation_config generationConfig generateContent streamGenerateContent safety_settings safetySettings
		system_instruction systemInstruction tool_config toolConfig candidate_count candidates finish_reason
		properties description additionalProperties items enum anyOf oneOf allOf const string integer number boolean array null true
		false minimum maximum minLength maxLength minItems maxItems pattern format
		encoding_format dimensions query top_n voice speed response language embedding embeddings rerank
		error errors code param status invalid_request_error authentication_error permission_error not_found_error rate_limit_error
		api_error overloaded_error server_error insufficient_quota invalid_api_key model_not_found context_length_exceeded
		rate_limit_exceeded limit_requests quota_exceeded rate_limited throttling timeout internal_error internal_server_error bad_request
		not_found unauthorized forbidden access_denied invalid_parameter invalid_argument content_filter unsupported_parameter unsupported_value missing_required_parameter
		INVALID_ARGUMENT NOT_FOUND PERMISSION_DENIED RESOURCE_EXHAUSTED UNAUTHENTICATED UNAVAILABLE InvalidParameter
		anthropic openai gemini anthropic-version anthropic-beta authorization api_key token tokens request requests
	`) {
		var word strings.Builder
		normalize(w, func(r rune, _, _ int, _ bool) { word.WriteRune(r) })
		words[word.String()] = true
	}
	return words
}()

// ordinaryWords are words that providers use to explain an error, and the common
// words of English around them. Two words in a row count as a quote only when
// neither is one of these.
var ordinaryWords = func() map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.Fields(`
		a an the this that these those it its he she we you your our my me us they them their there here one two three first second last next
		is are was were be been being am do does did done doing has have had having will would can could should shall may might must
		cannot can't don't doesn't didn't isn't aren't wasn't won't not no nor yes and or but if then else than so as at by for from in into of off on
		onto out over to under up upon with within without via per when while where which who whom whose what why how because since
		until before after during between among against about above below again further once only also just even still yet already
		too very more most less least much many few some any all both each every other another such same own new old
		add added adding additional allow allowed allows disallowed apply applied appears argument attempt attempted attempts available
		account accounts access active address administrator agent aborted accept accepted actual amount answer api app application
		back backend bad balance base batch because become begin billing block blocked body bot bug build busy bytes
		cache call called calling calls cancel canceled cancelled capacity change changed character characters check client closed
		combination combined command complete completed completion completions concurrency concurrent configuration configured configure
		connect connected connection contact contain contained contains convert correct corresponding cost could count country create
		created creating credential credentials credit credits currently current custom customer
		daily data date day days debug decode default defined delete deleted denied deployment deprecated deployed describe details detected
		different directly disable disabled does down due duplicate during
		edit either empty enable enabled encoding encountered end ended endpoint engine enough ensure enter entity equal error errors
		exact exactly exceed exceeded exceeds except exception execute executing exist existing exists expected expired extra
		fail failed failing fails failure feature features fetch field fields file files filter filtered find fix follow followed
		following follows format formatted forbidden found free full function future
		gateway generate generated generating generation get getting give given go got great greater group
		handle handling header headers help high higher hit hour hours however html http https
		identifier ignored immediately implemented inactive inappropriate include included includes including incomplete incorrect
		increase information initial inner input inside instead insufficient internal invalid issue item items
		keep key keys kind know known
		large larger later latest least length less let level like limit limited limits line link list listed load loading local
		location long longer look low lower
		made maintenance make making malformed match matching max maximum mean media member memory message messages method might
		mime min minimum minute minutes misconfigured mismatch missing mode model models modify month monthly more multiple must
		name named names near need needed needs network never non none nothing null number numbers
		object occurred of offline ok old open operation option options order organization original otherwise outside overdue overloaded own
		page paid parameter parameters parse parsed parsing part parts pass passed path payload payment per permission permissions
		permitted place plan platform please point policy position possible prefix present previous price problem proceed process processed
		processing prohibited project proper properly property protocol provide provided provider provides proxy purchase put
		query question queue quota quotas
		range rate raw reach reached read reading reads ready reason receive received recent recharge redirect reduce refer reference
		refused region register registered reject rejected related release remaining remote remove removed renew repeat replace
		request requested requests require required requires reset resolve resource resources response responses rest restricted result results
		resume retried retry return returned returns review right role root route rule rules run running
		safe safety save scheme search section security see seems select selected send sending sends sent separate sequence server
		servers service services session set sets setting settings several short should show sign signature similar simple single size
		slow small some something soon source special specific specified specify standard start started state status step still
		stop stopped store stream streaming string structure submit submitted subscribed subscription such suitable support supported supports
		sure switch syntax system
		take taken target team tell temporarily temporary terms test text than thing think third thread throttled throttling time timed
		timeout times title together token tokens tool tools top total traffic trial try trying turn type types
		unable unauthorized unavailable under unexpected unique unknown unless unprocessable unrecognized unsupported until update updated
		upgrade upload upper url usage use used user users uses using usually
		valid validate validated validation value values variable verify version versions very violated violation violates visit
		wait waiting want warning way week weekly well whether while whole width window word words work working workspace write
		writing written wrong year yet zero
	`) {
		words[strings.ReplaceAll(w, "'", "")] = true
		for _, part := range strings.Split(w, "'") {
			words[part] = true
		}
	}
	return words
}()

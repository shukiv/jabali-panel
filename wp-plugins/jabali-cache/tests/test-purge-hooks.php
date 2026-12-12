<?php
/** Standalone cache-purge hook tests; no WordPress installation required. */
if ( 'cli' !== PHP_SAPI ) {
	exit;
}
error_reporting( E_ALL );
define( 'ABSPATH', __DIR__ . '/' );
define( 'JABALI_CACHE_NGINX_SPOOL', sys_get_temp_dir() . '/jabali-cache-purge-' . getmypid() );
@mkdir( JABALI_CACHE_NGINX_SPOOL, 0700, true );
$GLOBALS['jc_actions'] = array();
$GLOBALS['jc_filters'] = array();
$GLOBALS['jc_posts'] = array();
$GLOBALS['jc_revisions'] = array();
$GLOBALS['jc_autosaves'] = array();
function add_action( $hook, $callback, $priority = 10, $accepted_args = 1 ) { $GLOBALS['jc_actions'][ $hook ] = $callback; }
function add_filter( $hook, $callback, $priority = 10, $accepted_args = 1 ) { $GLOBALS['jc_filters'][ $hook ] = array( 'callback' => $callback, 'priority' => $priority, 'accepted_args' => $accepted_args ); }
function register_activation_hook() {}
function register_deactivation_hook() {}
function is_admin() { return false; }
function get_post_type( $id ) { return $GLOBALS['jc_posts'][ $id ]['type'] ?? ''; }
function get_post_status( $id ) { return $GLOBALS['jc_posts'][ $id ]['status'] ?? ''; }
function wp_is_post_revision( $id ) { return ! empty( $GLOBALS['jc_revisions'][ $id ] ); }
function wp_is_post_autosave( $id ) { return ! empty( $GLOBALS['jc_autosaves'][ $id ] ); }
function home_url() { return 'https://example.test/'; }
function wp_parse_url( $url, $component = -1 ) { return parse_url( $url, $component ); }
function wp_json_encode( $value ) { return json_encode( $value ); }

$tests = 0;
$failed = 0;
function jc_assert( $condition, $message ) {
	global $tests, $failed;
	$tests++;
	if ( $condition ) { echo "  ok   - {$message}\n"; } else { $failed++; echo "  FAIL - {$message}\n"; }
}
function jc_clear_spool() {
	foreach ( glob( JABALI_CACHE_NGINX_SPOOL . '/*' ) as $file ) { unlink( $file ); }
}
function jc_spool_requests() {
	$requests = array();
	foreach ( glob( JABALI_CACHE_NGINX_SPOOL . '/*.json' ) as $file ) { $requests[] = json_decode( file_get_contents( $file ), true ); }
	return $requests;
}
class Elementor_Test_Document {
	private $id;
	private $post;
	public function __construct( $id, $post = null ) { $this->id = $id; $this->post = $post; }
	public function get_main_id() { return $this->id; }
	public function get_post() { return $this->post; }
}

require __DIR__ . '/../jabali-cache.php';

jabali_cache_register_purge_hooks();
echo "Purge hook registration:\n";
foreach ( array( 'elementor/core/files/clear_cache', 'elementor/document/after_save', 'upgrader_process_complete', 'activated_plugin', 'deactivated_plugin', 'wp_update_nav_menu' ) as $hook ) {
	jc_assert( isset( $GLOBALS['jc_actions'][ $hook ] ), "{$hook} is registered" );
}
jc_assert( ( $GLOBALS['jc_actions']['elementor/core/files/clear_cache'] ?? null ) === 'jabali_cache_purge_pages', 'Elementor CSS clear uses whole-domain purge' );
jc_assert( ( $GLOBALS['jc_actions']['elementor/document/after_save'] ?? null ) === 'jabali_cache_purge_elementor_document', 'Elementor document save uses guarded handler' );
jc_assert( ( $GLOBALS['jc_filters']['pre_update_option']['callback'] ?? null ) === 'jabali_cache_heal_stale_option' && ( $GLOBALS['jc_filters']['pre_update_option']['priority'] ?? null ) === PHP_INT_MAX, 'option update uses stale-cache repair filter at maximum priority' );

if ( function_exists( 'jabali_cache_purge_elementor_document' ) ) {
	$handler = 'jabali_cache_purge_elementor_document';
	$GLOBALS['jc_posts'][11] = array( 'type' => 'page', 'status' => 'publish' );
	$GLOBALS['jc_posts'][12] = array( 'type' => 'elementor_library', 'status' => 'draft' );
	$GLOBALS['jc_posts'][13] = array( 'type' => 'elementor_library', 'status' => 'publish' );
	$GLOBALS['jc_revisions'][13] = true;
	$GLOBALS['jc_posts'][14] = array( 'type' => 'elementor_library', 'status' => 'publish' );
	$GLOBALS['jc_autosaves'][14] = true;
	foreach ( array( new Elementor_Test_Document( 11, (object) array( 'ID' => 11 ) ), new Elementor_Test_Document( 12, (object) array( 'ID' => 12 ) ), new Elementor_Test_Document( 13, (object) array( 'ID' => 13 ) ), new Elementor_Test_Document( 14, (object) array( 'ID' => 14 ) ) ) as $ignored ) { $handler( $ignored ); }
	jc_assert( count( jc_spool_requests() ) === 0, 'page, draft, revision and autosave documents do not purge' );

	$GLOBALS['jc_posts'][10] = array( 'type' => 'elementor_library', 'status' => 'publish' );
	$handler( new Elementor_Test_Document( 10, (object) array( 'ID' => 10 ) ) );
	$requests = jc_spool_requests();
	jc_assert( count( $requests ) === 1 && $requests[0]['paths'] === array(), 'published Elementor library document purges whole domain once' );
	$handler( new stdClass() );
	jc_assert( count( jc_spool_requests() ) === 1, 'document without Elementor methods does not fatal or add a purge' );
	jc_clear_spool();
	$error_log = sys_get_temp_dir() . '/jabali-cache-purge-error-' . getmypid() . '.log';
	ini_set( 'error_log', $error_log );
	chmod( JABALI_CACHE_NGINX_SPOOL, 0500 );
	jabali_cache_purge_nginx();
	$error = file_exists( $error_log ) ? file_get_contents( $error_log ) : '';
	jc_assert( false !== strpos( $error, 'jabali-cache: page cache purge request could not be written to ' . JABALI_CACHE_NGINX_SPOOL ), 'unwritable purge spool is reported to the PHP error log' );
	chmod( JABALI_CACHE_NGINX_SPOOL, 0700 );
	if ( file_exists( $error_log ) ) { unlink( $error_log ); }
}
jc_clear_spool();
rmdir( JABALI_CACHE_NGINX_SPOOL );
echo "\n{$tests} tests, {$failed} failed\n";
exit( $failed > 0 ? 1 : 0 );

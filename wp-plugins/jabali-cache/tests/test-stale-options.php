<?php
/** Standalone tests for bounded option TTLs and stale option self-healing. */
if ( 'cli' !== PHP_SAPI ) { exit; }
error_reporting( E_ALL );
define( 'ABSPATH', __DIR__ . '/' );
define( 'JABALI_CACHE_NGINX_SPOOL', sys_get_temp_dir() . '/jabali-cache-stale-options-' . getmypid() );
$GLOBALS['jc_filters'] = array();
$GLOBALS['jc_deleted'] = array();
$GLOBALS['jc_external_cache'] = true;
function add_action( $hook, $callback, $priority = 10, $accepted_args = 1 ) {}
function add_filter( $hook, $callback, $priority = 10, $accepted_args = 1 ) { $GLOBALS['jc_filters'][ $hook ] = array( 'callback' => $callback, 'priority' => $priority, 'accepted_args' => $accepted_args ); }
function register_activation_hook() {}
function register_deactivation_hook() {}
function is_admin() { return false; }
function wp_using_ext_object_cache() { return $GLOBALS['jc_external_cache']; }
function maybe_serialize( $value ) { return is_array( $value ) || is_object( $value ) ? serialize( $value ) : $value; }
function wp_cache_delete( $key, $group = '' ) { $GLOBALS['jc_deleted'][] = array( $key, $group ); return true; }
function is_multisite() { return false; }
function get_current_blog_id() { return 1; }

$tests = 0;
$failed = 0;
function jc_assert( $condition, $message ) {
	global $tests, $failed;
	$tests++;
	if ( $condition ) { echo "  ok   - {$message}\n"; } else { $failed++; echo "  FAIL - {$message}\n"; }
}
class JC_Recording_Client {
	public $ttls = array();
	public function is_connected() { return true; }
	public function connect() { return true; }
	public function generation( $key ) { return '1'; }
	public function set( $key, $value, $ttl, $keepttl = false ) { $this->ttls[] = $ttl; return true; }
	public function close() {}
}
class JC_Test_WPDB {
	public $options = 'wp_options';
	public $value;
	public $queries = array();
	public function prepare( $query, $value ) { return str_replace( '%s', "'" . addslashes( $value ) . "'", $query ); }
	public function get_var( $query ) { $this->queries[] = $query; return $this->value; }
}
require __DIR__ . '/../jabali-cache.php';
require __DIR__ . '/../includes/class-object-cache.php';

$cfg = Jabali_Cache_Config::load();
$cfg['maxttl'] = 0;
$cfg['prefix'] = 'jc:options-test:';
Jabali_Cache_Config::set( $cfg );
$cache = new Jabali_Cache_Object_Cache();
$recording = new JC_Recording_Client();
$client_property = new ReflectionProperty( 'Jabali_Cache_Object_Cache', 'client' );
if ( PHP_VERSION_ID < 80100 ) {
	$client_property->setAccessible( true );
}
$client_property->setValue( $cache, $recording );
$cache->set( 'zero', 'value', 'options', 0 );
$cache->set( 'short', 'value', 'options', 60 );
$cache->set( 'ordinary', 'value', 'posts', 0 );
echo "Options group TTL:\n";
jc_assert( $recording->ttls === array( 3600, 60, 0 ), 'options TTL is capped at one hour, shorter TTL remains, other groups keep no-expiry behavior' );

jabali_cache_register_purge_hooks();
$filter_data = $GLOBALS['jc_filters']['pre_update_option'] ?? array();
$filter = $filter_data['callback'] ?? null;
jc_assert( $filter === 'jabali_cache_heal_stale_option' && ( $filter_data['priority'] ?? null ) === PHP_INT_MAX, 'stale-option repair filter is registered at maximum priority' );
if ( ! is_callable( $filter ) ) {
	$filter = function ( $value ) { return $value; };
}
$db = new JC_Test_WPDB();
$GLOBALS['wpdb'] = $db;
$expected = array( array( 'alloptions', 'options' ), array( 'elementor_version', 'options' ), array( 'notoptions', 'options' ) );
$GLOBALS['jc_deleted'] = array();
$db->value = '4.4.3';
$value = $filter( '4.4.3', 'elementor_version', '4.4.1' );
jc_assert( $value === '4.4.3' && $GLOBALS['jc_deleted'] === $expected, 'matching database value clears alloptions, option and notoptions and returns new value' );
jc_assert( count( $db->queries ) === 1 && strpos( $db->queries[0], 'SELECT option_value FROM wp_options WHERE option_name =' ) === 0, 'stale option check uses one prepared database query' );

$GLOBALS['jc_deleted'] = array();
$db->value = '5';
$value = $filter( 5, 'numeric_option', 4 );
jc_assert( $value === 5 && $GLOBALS['jc_deleted'] === array( array( 'alloptions', 'options' ), array( 'numeric_option', 'options' ), array( 'notoptions', 'options' ) ), 'integer option heals when the database stores its string form' );

$GLOBALS['jc_deleted'] = array();
$db->value = '1';
$value = $filter( true, 'boolean_option', false );
jc_assert( $value === true && $GLOBALS['jc_deleted'] === array( array( 'alloptions', 'options' ), array( 'boolean_option', 'options' ), array( 'notoptions', 'options' ) ), 'boolean true heals when the database stores 1' );

$GLOBALS['jc_deleted'] = array();
$db->value = null;
$value = $filter( '', 'missing_option', 'stale' );
jc_assert( $value === '' && $GLOBALS['jc_deleted'] === array(), 'missing database row does not heal an empty string option' );

$GLOBALS['jc_deleted'] = array();
$db->value = '4.4.2';
$value = $filter( '4.4.3', 'elementor_version', '4.4.1' );
jc_assert( $value === '4.4.3' && $GLOBALS['jc_deleted'] === array(), 'database value mismatch leaves caches untouched' );

$queries_before = count( $db->queries );
$value = $filter( '4.4.1', 'elementor_version', '4.4.1' );
jc_assert( $value === '4.4.1' && count( $db->queries ) === $queries_before, 'equal values skip the database query' );

$GLOBALS['jc_external_cache'] = false;
$value = $filter( '4.4.3', 'elementor_version', '4.4.1' );
jc_assert( $value === '4.4.3' && count( $db->queries ) === $queries_before && $GLOBALS['jc_deleted'] === array(), 'non-persistent object cache skips stale-option query and deletion' );

$cache->close();
echo "\n{$tests} tests, {$failed} failed\n";
exit( $failed > 0 ? 1 : 0 );

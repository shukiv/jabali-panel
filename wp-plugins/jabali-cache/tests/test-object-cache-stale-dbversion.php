<?php
/**
 * Jabali Cache — cached options from before a database upgrade are not served.
 *
 * A WordPress core update writes the new db_version while WP_INSTALLING is on,
 * so the cached alloptions are not updated and WordPress relies on its
 * wp_cache_flush() to drop them. When that invalidation does not reach Redis
 * (a request that read the old options races the upgrade, or the flush ran
 * while Redis was unreachable), the old alloptions stay cached with no expiry.
 * wp-admin then reads the old db_version and sends every visit to upgrade.php,
 * which reads the database, says "No update required", and loops (2026-12-02,
 * a customer site after a core update to 7.1.5: cached 60717, database 61833).
 *
 * The engine must treat cached alloptions whose db_version is not the code's
 * $wp_db_version as a miss and delete them, so WordPress reloads the options.
 *
 * Runs against an in-memory fake of the Redis client, shared by two engine
 * instances to stand for two requests.
 *
 *   php tests/test-object-cache-stale-dbversion.php
 *
 * @package Jabali_Cache
 */

// Command-line only: this is a test, not part of the plugin.
if ( 'cli' !== PHP_SAPI ) {
	exit;
}

error_reporting( E_ALL );

$tests  = 0;
$failed = 0;
function sd_assert( $cond, $msg ) {
	global $tests, $failed;
	$tests++;
	echo ( $cond ? '  ok   - ' : '  FAIL - ' ) . $msg . "\n";
	if ( ! $cond ) {
		$failed++;
	}
}

if ( ! function_exists( 'wp_suspend_cache_addition' ) ) {
	function wp_suspend_cache_addition( $suspend = null ) {
		return false; }
}
if ( ! function_exists( 'is_multisite' ) ) {
	function is_multisite() {
		return false; }
}
if ( ! function_exists( 'get_current_blog_id' ) ) {
	function get_current_blog_id() {
		return 1; }
}
if ( ! defined( 'ABSPATH' ) ) {
	define( 'ABSPATH', sys_get_temp_dir() . '/' );
}
require __DIR__ . '/../includes/lib.php';

$cfg           = Jabali_Cache_Config::load();
$cfg['socket'] = '/nonexistent/jc.sock';
$cfg['prefix'] = 'jc:sdtest:';
Jabali_Cache_Config::set( $cfg );

require __DIR__ . '/../includes/class-object-cache.php';

/** In-memory stand-in for Redis, shared by every instance (one "server"). */
class SD_Fake_Client extends Jabali_Cache_Client {
	/** @var array<string,string> */
	public static $store = array();
	public function connect() {
		return true; }
	public function is_connected() {
		return true; }
	public function get( $key ) {
		return isset( self::$store[ $key ] ) ? self::$store[ $key ] : false; }
	public function set( $key, $value, $ttl = 0, $keepttl = false ) {
		self::$store[ $key ] = (string) $value;
		return true;
	}
	public function add( $key, $value, $ttl = 0 ) {
		if ( isset( self::$store[ $key ] ) ) {
			return false;
		}
		self::$store[ $key ] = (string) $value;
		return true;
	}
	public function del( $keys ) {
		$n = 0;
		foreach ( (array) $keys as $k ) {
			if ( isset( self::$store[ $k ] ) ) {
				unset( self::$store[ $k ] );
				$n++;
			}
		}
		return $n;
	}
	public function incr( $key, $by = 1 ) {
		$v                   = isset( self::$store[ $key ] ) ? (int) self::$store[ $key ] : 0;
		self::$store[ $key ] = (string) ( $v + $by );
		return $v + $by;
	}
}

/** A fresh engine (a new request) talking to the shared fake. */
function sd_engine() {
	global $cfg;
	$c = new Jabali_Cache_Object_Cache();
	$p = new ReflectionProperty( 'Jabali_Cache_Object_Cache', 'client' );
	$p->setAccessible( true );
	$p->setValue( $c, new SD_Fake_Client( $cfg ) );
	return $c;
}

/** Keys in the fake whose name ends with $suffix. */
function sd_keys_ending( $suffix ) {
	$out = array();
	foreach ( array_keys( SD_Fake_Client::$store ) as $k ) {
		if ( substr( $k, -strlen( $suffix ) ) === $suffix ) {
			$out[] = $k;
		}
	}
	return $out;
}

echo "Cached options from before a database upgrade:\n";

// The site ran WordPress with database version 60717; its options got cached.
$GLOBALS['wp_db_version'] = 60717;
$old                      = array(
	'db_version' => '60717',
	'siteurl'    => 'https://example.test',
);
sd_assert( true === sd_engine()->set( 'alloptions', $old, 'options' ), 'options cached under the old version' );

// The same version reads them back: nothing changes for a site in step.
$found = null;
$got   = sd_engine()->get( 'alloptions', 'options', false, $found );
sd_assert( true === $found && is_array( $got ) && '60717' === $got['db_version'], 'matching db_version is a hit' );

// Core is updated (code now 61833) and the invalidation never reached Redis.
$GLOBALS['wp_db_version'] = 61833;
$found                    = null;
$got                      = sd_engine()->get( 'alloptions', 'options', false, $found );
sd_assert( false === $got && false === $found, 'old db_version is a miss, so WordPress reloads from the database' );
sd_assert( array() === sd_keys_ending( ':alloptions' ), 'the stale alloptions key is deleted' );

// WordPress reloads the options from the database (now 61833) and caches them.
$new = array(
	'db_version' => '61833',
	'siteurl'    => 'https://example.test',
);
sd_assert( true === sd_engine()->add( 'alloptions', $new, 'options' ), 'reloaded options are cached again' );
$found = null;
$got   = sd_engine()->get( 'alloptions', 'options', false, $found );
sd_assert( true === $found && '61833' === $got['db_version'], 'next request gets the current options' );

// Only alloptions is checked: another options key that happens to hold a
// db_version field, or alloptions in another group, is served as cached.
sd_engine()->set( 'other', array( 'db_version' => '1' ), 'options' );
$found = null;
sd_engine()->get( 'other', 'options', false, $found );
sd_assert( true === $found, 'another options key is not checked' );
sd_engine()->set( 'alloptions', array( 'db_version' => '1' ), 'site-options' );
$found = null;
sd_engine()->get( 'alloptions', 'site-options', false, $found );
sd_assert( true === $found, 'alloptions in another group is not checked' );

// Without a db_version (an odd site, or a partial array) nothing is dropped.
sd_engine()->set( 'alloptions', array( 'siteurl' => 'https://example.test' ), 'options' );
$found = null;
sd_engine()->get( 'alloptions', 'options', false, $found );
sd_assert( true === $found, 'alloptions without db_version is served' );

echo "\n{$tests} tests, {$failed} failed\n";
exit( $failed > 0 ? 1 : 0 );

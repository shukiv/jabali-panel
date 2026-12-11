<?php
/**
 * Jabali Cache — a batched write never holds the whole batch twice.
 *
 * Saving a post with many large revisions primes all of them through one
 * add_multiple() call. The batch used to be serialized in full before it was
 * sent, and the send buffer held it again, which ran a site past a 1 GB
 * memory limit. Now it is sent in pieces of about BATCH_BYTES.
 *
 *   php tests/test-object-cache-batch-memory.php
 *   JABALI_TEST_REDIS=/run/redis/redis.sock php tests/test-object-cache-batch-memory.php
 *
 * @package Jabali_Cache
 */

// Command-line only: this is a test, not part of the plugin.
if ( 'cli' !== PHP_SAPI ) {
	exit;
}

error_reporting( E_ALL );
ini_set( 'memory_limit', '512M' );

$tests  = 0;
$failed = 0;
function oc_assert( $cond, $msg ) {
	global $tests, $failed;
	$tests++;
	echo ( $cond ? "  ok   - " : "  FAIL - " ) . $msg . "\n";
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

$live            = getenv( 'JABALI_TEST_REDIS' );
$cfg             = Jabali_Cache_Config::load();
$cfg['socket']   = $live ? $live : '/nonexistent/jc.sock';
$cfg['database'] = 1;
$cfg['timeout']  = 1.0;
$cfg['prefix']   = 'jc:bmtest' . getmypid() . ':';
$cfg['username'] = (string) getenv( 'JABALI_TEST_REDIS_USER' );
$cfg['password'] = (string) getenv( 'JABALI_TEST_REDIS_PASS' );
Jabali_Cache_Config::set( $cfg );

require __DIR__ . '/../includes/class-object-cache.php';

echo $live ? "Batch memory (live: {$live}):\n" : "Batch memory (in-memory; no live Redis):\n";

if ( ! function_exists( 'memory_reset_peak_usage' ) ) {
	echo "  skip - needs PHP 8.2+ (memory_reset_peak_usage)\n";
	exit( 0 );
}

$c     = new Jabali_Cache_Object_Cache();
$n     = 96;
$size  = 1 << 20;
$bound = 40 << 20; // well under the 96 MB a second full copy would take.
foreach ( array( 'add_multiple', 'set_multiple' ) as $fn ) {
	$group = 'bm_' . $fn;
	$data  = array();
	for ( $i = 0; $i < $n; $i++ ) {
		$data[ "big{$i}" ] = str_repeat( chr( 65 + $i % 26 ), $size ) . $i;
	}
	$base = memory_get_usage();
	memory_reset_peak_usage();
	$out  = $c->$fn( $data, $group );
	$grew = memory_get_peak_usage() - $base;
	oc_assert( $n === count( array_filter( $out ) ), "{$fn} stores all {$n} values" );
	oc_assert( $grew < $bound, sprintf( '%s of %d MB peaks at +%.1f MB (bound %d MB)', $fn, ( $n * $size ) >> 20, $grew / 1048576, $bound >> 20 ) );
	oc_assert( $data['big95'] === $c->get( 'big95', $group ) && $data['big0'] === $c->get( 'big0', $group ), "{$fn} values read back" );
	if ( $live ) {
		$c2 = new Jabali_Cache_Object_Cache();
		oc_assert( $data['big95'] === $c2->get( 'big95', $group ) && $data['big7'] === $c2->get( 'big7', $group ), "{$fn} values persisted to Redis (first and last piece)" );
	}
	unset( $data );
	$c->flush_runtime();
}

// add_multiple across pieces keeps NX semantics: a key already cached is refused, the rest are added.
$c->set( 'have', 'old', 'bm_nx' );
$data = array( 'have' => 'new' );
for ( $i = 0; $i < 12; $i++ ) {
	$data[ "x{$i}" ] = str_repeat( 'z', $size ) . $i;
}
$out = $c->add_multiple( $data, 'bm_nx' );
oc_assert( false === $out['have'] && 'old' === $c->get( 'have', 'bm_nx' ), 'add_multiple refuses a key already cached' );
oc_assert( 12 === count( array_filter( $out ) ) && $data['x11'] === $c->get( 'x11', 'bm_nx' ), 'add_multiple adds the rest' );

if ( $live ) {
	$c->flush();
}

echo "\n{$tests} tests, {$failed} failed\n";
exit( $failed ? 1 : 0 );

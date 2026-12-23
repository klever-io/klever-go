;; permission-updater updates another account's permissions, which that account must allow.
;; Build it with wat2wasm (wabt): `wat2wasm permission-updater.wat -o permission-updater.wasm`.
;;
;; update(address, permissions...) stores "ran" = 1, then calls KleverUpdateAccountPermission on the
;; address once for each encoded list of permissions.
(module
 (import "env" "getNumArguments" (func $getNumArguments (result i32)))
 (import "env" "getArgument" (func $getArgument (param i32 i32) (result i32)))
 (import "env" "getSCAddress" (func $getSCAddress (param i32)))
 (import "env" "getGasLeft" (func $getGasLeft (result i64)))
 (import "env" "storageStore" (func $storageStore (param i32 i32 i32 i32) (result i32)))
 (import "env" "executeOnDestContext" (func $executeOnDestContext (param i64 i32 i32 i32 i32 i32 i32 i32) (result i32)))
 (memory (export "memory") 1)
 (data (i32.const 1024) "KleverUpdateAccountPermission")
 (data (i32.const 1056) "ran")
 (data (i32.const 1060) "\01")
 ;; 1088: this contract's address, 1120: a zero call value, 1152: the two argument lengths,
 ;; 2048: the arguments, one after the other
 (func (export "init"))
 (func (export "update")
  (local $i i32)
  (drop (call $storageStore (i32.const 1056) (i32.const 3) (i32.const 1060) (i32.const 1)))
  (call $getSCAddress (i32.const 1088))
  (i32.store (i32.const 1152) (call $getArgument (i32.const 0) (i32.const 2048)))
  (local.set $i (i32.const 1))
  (block $done
   (loop $next
    (br_if $done (i32.ge_s (local.get $i) (call $getNumArguments)))
    (i32.store (i32.const 1156)
     (call $getArgument (local.get $i) (i32.add (i32.const 2048) (i32.load (i32.const 1152)))))
    (drop (call $executeOnDestContext
     (call $getGasLeft) (i32.const 1088) (i32.const 1120)
     (i32.const 1024) (i32.const 29)
     (i32.const 2) (i32.const 1152) (i32.const 2048)))
    (local.set $i (i32.add (local.get $i) (i32.const 1)))
    (br $next)))))

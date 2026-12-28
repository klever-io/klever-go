;; storage-writer stores a value under a key of its caller's choice.
;; Build it with wat2wasm (wabt): `wat2wasm storage-writer.wat -o storage-writer.wasm`.
;;
;; write(key, value) stores the value in the contract's own storage.
(module
 (import "env" "getArgument" (func $getArgument (param i32 i32) (result i32)))
 (import "env" "storageStore" (func $storageStore (param i32 i32 i32 i32) (result i32)))
 (memory (export "memory") 1)
 ;; 1024: the key, 2048: the value
 (func (export "init"))
 (func (export "write")
  (drop (call $storageStore
   (i32.const 1024) (call $getArgument (i32.const 0) (i32.const 1024))
   (i32.const 2048) (call $getArgument (i32.const 1) (i32.const 2048))))))

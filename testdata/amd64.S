# Tiny, libc-free Linux/x86-64 ELF used by TestAMD64Guest.
# clang -target x86_64-linux-gnu -c amd64.S -o amd64.o
# llvm-objcopy --only-section=.text -O binary amd64.o amd64.elf
.text
.set base, 0x400000
header:
    .ascii "\177ELF\2\1\1"
    .zero 9
    .short 2, 62
    .long 1
    .quad base + (start-header), 64, 0
    .long 0
    .short 64, 56, 1, 0, 0, 0
    .long 1, 5
    .quad 0, base, base, end-header, end-header, 4096

start:
    # An anonymous private mapping that is already writable before fork.
    mov $9, %eax
    xor %edi, %edi
    mov $4096, %esi
    mov $3, %edx
    mov $0x22, %r10d
    mov $-1, %r8
    xor %r9d, %r9d
    syscall
    test %rax, %rax
    js fail
    mov %rax, %r12
    movb $17, (%r12)
    mov $57, %eax
    syscall
    test %rax, %rax
    js fail
    jnz parent
    movb $42, (%r12)
    cmpb $42, (%r12)
    jne fail
    xor %edi, %edi
    jmp exit

parent:
    mov %rax, %rdi
    pushq $-1
    mov %rsp, %rsi
    xor %edx, %edx
    xor %r10d, %r10d
    mov $61, %eax
    syscall
    test %rax, %rax
    js fail
    cmpl $0, (%rsp)
    jne fail
    cmpb $17, (%r12)
    jne fail

    # A signal handler clobbers low and high XMM registers. rt_sigreturn
    # must restore both from the x86 Linux signal frame.
    mov $13, %eax
    mov $10, %edi
    lea action(%rip), %rsi
    xor %edx, %edx
    mov $8, %r10d
    syscall
    test %eax, %eax
    jnz fail
    pcmpeqb %xmm0, %xmm0
    pcmpeqb %xmm15, %xmm15
    mov $39, %eax
    syscall
    mov %eax, %edi
    mov $10, %esi
    mov $62, %eax
    syscall
    test %eax, %eax
    jnz fail
    cmpb $99, 1(%r12)
    jne fail
    pmovmskb %xmm0, %eax
    cmp $65535, %eax
    jne fail
    pmovmskb %xmm15, %eax
    cmp $65535, %eax
    jne fail

    # In an x86 utsname, the fifth 65-byte field is machine.
    sub $400, %rsp
    mov %rsp, %rdi
    mov $63, %eax
    syscall
    test %eax, %eax
    jnz fail
    lea 260(%rsp), %rsi
    mov $6, %edx
    mov $1, %edi
    mov $1, %eax
    syscall
    mov $42, %edi
    jmp exit
fail:
    mov $1, %edi
exit:
    mov $60, %eax
    syscall
    ud2
handler:
    movb $99, 1(%r12)
    pxor %xmm0, %xmm0
    pxor %xmm15, %xmm15
    ret
restorer:
    mov $15, %eax
    syscall
    ud2
.balign 8
action:
    .quad base+(handler-header), 0x04000000, base+(restorer-header), 0
end:

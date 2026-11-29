#!/bin/sh
# usage: cpu.sh <pid> -- prints "utime+stime ticks rss_kb"
awk '{print $14+$15}' /proc/$1/stat; grep VmRSS /proc/$1/status | awk '{print $2}'
